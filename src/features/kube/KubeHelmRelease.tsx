import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { EditorState } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { kubeApi, type HelmRelease } from "../../ipc/kubeApi";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { t } from "../../i18n";
import { tabListKeys } from "../../ui/rovingKeys";

type ReleaseTab = "values" | "computed" | "manifest" | "notes" | "history" | "diff";
type DiffPart = "manifest" | "values" | "computedValues";

const readOnly = [EditorView.editable.of(false), EditorState.readOnly.of(true)];

// TextDiff shows two texts side by side with their changes marked; the merge view loads on demand.
export function TextDiff({ before, after }: { before: string; after: string }) {
  const hostRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    let active = true;
    let view: { destroy: () => void } | undefined;
    import("@codemirror/merge")
      .then(({ MergeView }) => {
        if (!active || !hostRef.current) return;
        view = new MergeView({
          a: { doc: before, extensions: readOnly },
          b: { doc: after, extensions: readOnly },
          parent: hostRef.current,
          collapseUnchanged: { margin: 3, minSize: 6 },
        });
      })
      .catch(() => undefined);
    return () => {
      active = false;
      view?.destroy();
    };
  }, [before, after]);
  if (before === after) return <div className="text-xs text-neutral-500">{t("No differences")}</div>;
  return <div ref={hostRef} data-testid="kube-helm-diff" className="min-h-0 flex-1 overflow-auto rounded border border-neutral-800 font-mono text-[11px]" />;
}

function Text({ text, testId }: { text: string; testId: string }) {
  return <pre data-testid={testId} className="whitespace-pre rounded bg-neutral-950 p-2 font-mono text-[11px] text-neutral-200">{text}</pre>;
}

// KubeHelmRelease shows one release: its values (as given and as computed over the chart defaults), the rendered
// manifest, the notes, the revision history and a diff between two revisions. Credentials are redacted by the
// backend.
export function KubeHelmRelease({ assetId, release, onUninstall }: { assetId: string; release: HelmRelease; onUninstall: () => void }) {
  const [tab, setTab] = useState<ReleaseTab>("values");
  const { namespace, name } = release;
  const detail = useQuery({
    queryKey: ["kube-helm-release", assetId, namespace, name, 0],
    queryFn: () => kubeApi.helmRelease(assetId, namespace, name),
    retry: false,
    refetchOnWindowFocus: false,
  });
  const history = useQuery({
    queryKey: ["kube-helm-history", assetId, namespace, name],
    queryFn: () => kubeApi.helmHistory(assetId, namespace, name),
    enabled: tab === "history" || tab === "diff",
    retry: false,
    refetchOnWindowFocus: false,
  });
  const tabs: { id: ReleaseTab; label: string }[] = [
    { id: "values", label: t("Values") },
    { id: "computed", label: t("Computed values") },
    { id: "manifest", label: t("Manifest") },
    { id: "notes", label: t("Notes") },
    { id: "history", label: t("History") },
    { id: "diff", label: t("Diff") },
  ];
  const data = detail.data;
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2" data-testid="kube-helm-release">
      <div className="flex flex-wrap items-center gap-2">
        <span className="min-w-0 flex-1 truncate font-medium">
          {namespace}/{name} · {release.chart}-{release.chartVersion} · {t("revision {revision}", { revision: release.revision })} · {release.status}
        </span>
        <span className="text-xs text-neutral-500">{t("Rollback is not offered here; use the helm CLI, which runs the chart's hooks.")}</span>
        <button type="button" className="nx-btn nx-btn-danger" onClick={onUninstall}>{t("Uninstall")}</button>
      </div>
      {data?.mismatch && (
        <div className="text-xs text-amber-300" data-testid="kube-helm-mismatch">
          {t("The stored release names another release, namespace or revision than its storage object; the storage object's are shown, and it cannot be uninstalled here.")}
        </div>
      )}
      <div role="tablist" className="flex gap-1" onKeyDown={tabListKeys}>
        {tabs.map((item) => (
          <button
            key={item.id}
            type="button"
            role="tab"
            aria-selected={tab === item.id}
            tabIndex={tab === item.id ? 0 : -1}
            className={`nx-btn ${tab === item.id ? "nx-btn-primary" : "nx-btn-ghost"}`}
            onClick={() => setTab(item.id)}
          >
            {item.label}
          </button>
        ))}
      </div>
      <div className="flex min-h-0 flex-1 flex-col overflow-auto">
        {detail.error && tab !== "history" && tab !== "diff" && <div className="text-xs text-red-300">{describeError(detail.error)}</div>}
        {!data && !detail.error && tab !== "history" && tab !== "diff" && <div className="text-xs text-neutral-500">{t("Loading…")}</div>}
        {data && tab === "values" && <Text testId="kube-helm-values" text={data.values} />}
        {data && tab === "computed" && <Text testId="kube-helm-computed" text={data.computedValues} />}
        {data && tab === "manifest" && <Text testId="kube-helm-manifest" text={data.manifest} />}
        {data && tab === "notes" && (data.notes ? <Text testId="kube-helm-notes" text={data.notes} /> : <div className="text-xs text-neutral-500">{t("The chart has no notes")}</div>)}
        {(tab === "history" || tab === "diff") && history.error && <div className="text-xs text-red-300">{describeError(history.error)}</div>}
        {tab === "history" && history.data && (
          <table className="w-full text-left text-xs" data-testid="kube-helm-history">
            <thead className="bg-neutral-900">
              <tr>
                <th className="px-2 py-1">{t("Revision")}</th>
                <th className="px-2 py-1">{t("Updated")}</th>
                <th className="px-2 py-1">{t("Status")}</th>
                <th className="px-2 py-1">{t("Chart")}</th>
                <th className="px-2 py-1">{t("App version")}</th>
                <th className="px-2 py-1">{t("Description")}</th>
              </tr>
            </thead>
            <tbody>
              {history.data.map((entry) => (
                <tr key={entry.revision} className="border-t border-neutral-800/60">
                  <td className="px-2 py-1">{entry.revision}</td>
                  <td className="whitespace-nowrap px-2 py-1">{entry.updated ?? ""}</td>
                  <td className="px-2 py-1">{entry.status}</td>
                  <td className="whitespace-nowrap px-2 py-1">{entry.error ? entry.error : `${entry.chart}-${entry.chartVersion}`}</td>
                  <td className="px-2 py-1">{entry.appVersion ?? ""}</td>
                  <td className="px-2 py-1">{entry.description ?? ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {tab === "diff" && history.data && <RevisionDiff assetId={assetId} release={release} revisions={history.data.map((entry) => entry.revision)} />}
      </div>
    </div>
  );
}

function RevisionDiff({ assetId, release, revisions }: { assetId: string; release: HelmRelease; revisions: number[] }) {
  const [from, setFrom] = useState(revisions[1] ?? revisions[0] ?? 0);
  const [to, setTo] = useState(revisions[0] ?? 0);
  const [part, setPart] = useState<DiffPart>("manifest");
  const read = (revision: number) => ({
    queryKey: ["kube-helm-release", assetId, release.namespace, release.name, revision],
    queryFn: () => kubeApi.helmRelease(assetId, release.namespace, release.name, revision),
    enabled: revision > 0,
    retry: false,
    refetchOnWindowFocus: false,
  });
  const before = useQuery(read(from));
  const after = useQuery(read(to));
  if (revisions.length < 2) return <div className="text-xs text-neutral-500">{t("The release has only one revision")}</div>;
  const options = revisions.map((revision) => ({ value: String(revision), label: t("revision {revision}", { revision }) }));
  const failure = before.error ?? after.error;
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <Select ariaLabel={t("From revision")} value={String(from)} options={options} onChange={(value) => setFrom(Number(value))} />
        <span>→</span>
        <Select ariaLabel={t("To revision")} value={String(to)} options={options} onChange={(value) => setTo(Number(value))} />
        <Select
          ariaLabel={t("Compare")}
          value={part}
          options={[
            { value: "manifest", label: t("Manifest") },
            { value: "values", label: t("Values") },
            { value: "computedValues", label: t("Computed values") },
          ]}
          onChange={(value) => setPart(value as DiffPart)}
        />
        <span className="text-xs text-neutral-500">{t("Redacted values compare equal even when they changed.")}</span>
      </div>
      {failure && <div className="text-xs text-red-300">{describeError(failure)}</div>}
      {before.data && after.data ? <TextDiff before={before.data[part]} after={after.data[part]} /> : !failure && <div className="text-xs text-neutral-500">{t("Loading…")}</div>}
    </div>
  );
}
