import { useState } from "react";
import { IconActivity, IconArrowLeft, IconClose, IconLayers, IconRefresh, IconRestart, IconTerminal, IconTrash } from "../../../src/ui/icons";
import { ConfirmDialog, pick, useToasts, type DemoProps } from "./common";

const copy = {
  zh: {
    overview: "Kubernetes 总览", clusterColumns: ["集群", "可达性", "版本", "就绪节点", "未运行的 Pod", "Warning"],
    reachable: "可达", production: "生产环境",
    resources: "资源", helm: "Helm release", namespace: "命名空间", filter: "按名称筛选", refresh: "刷新",
    columns: ["名称", "就绪", "状态", "重启", "运行时长"],
    tabs: { yaml: "YAML", events: "事件", logs: "日志" }, shell: "Shell", close: "关闭详情", back: "返回列表",
    restart: "重启", scale: "扩缩容", remove: "删除", denied: "你的集群权限不允许此操作",
    confirm: "确认", cancel: "取消", ok: "重启",
    restartConfirm: (name: string) => `重启 ${name} 的 Pod？`,
    restarted: (name: string) => `已重启 ${name}`, notInDemo: "示例中未包含该视图",
    noEvents: "没有事件",
  },
  en: {
    overview: "Kubernetes overview", clusterColumns: ["Cluster", "Reachability", "Version", "Nodes ready", "Pods not running", "Warnings"],
    reachable: "Reachable", production: "Production",
    resources: "Resources", helm: "Helm releases", namespace: "Namespace", filter: "Filter by name", refresh: "Refresh",
    columns: ["Name", "Ready", "Status", "Restarts", "Age"],
    tabs: { yaml: "YAML", events: "Events", logs: "Logs" }, shell: "Shell", close: "Close details", back: "Back",
    restart: "Restart", scale: "Scale", remove: "Delete", denied: "Your cluster permissions do not allow this",
    confirm: "Confirm", cancel: "Cancel", ok: "Restart",
    restartConfirm: (name: string) => `Restart the pods of ${name}?`,
    restarted: (name: string) => `Restarted ${name}`, notInDemo: "This view is not part of the demo",
    noEvents: "No events",
  },
};

const clusters = [
  { name: "prod-cluster", version: "v1.31.4", nodes: "6/6", notRunning: 0, warnings: 0, production: true },
  { name: "staging", version: "v1.31.4", nodes: "3/3", notRunning: 1, warnings: 3, production: false },
];

interface Pod { name: string; ready: string; status: "Running" | "CrashLoopBackOff" | "Completed"; restarts: number; age: string }

const pods: Pod[] = [
  { name: "api-7d9c6b5f4-2kq8x", ready: "1/1", status: "Running", restarts: 0, age: "3d" },
  { name: "api-7d9c6b5f4-9wz5m", ready: "1/1", status: "Running", restarts: 0, age: "3d" },
  { name: "worker-5b8f7c9d6-lt4rp", ready: "0/1", status: "CrashLoopBackOff", restarts: 7, age: "42m" },
  { name: "redis-0", ready: "1/1", status: "Running", restarts: 1, age: "12d" },
  { name: "migrate-28914250-x7d2k", ready: "0/1", status: "Completed", restarts: 0, age: "6h" },
];

const yaml = (pod: Pod) => `apiVersion: v1
kind: Pod
metadata:
  name: ${pod.name}
  namespace: default
  labels:
    app: ${pod.name.split("-")[0]}
spec:
  containers:
    - name: ${pod.name.split("-")[0]}
      image: registry.example.com/${pod.name.split("-")[0]}:2.4
      resources:
        limits: { cpu: 500m, memory: 512Mi }
status:
  phase: ${pod.status === "Completed" ? "Succeeded" : "Running"}`;

const events: Record<string, string[]> = {
  "worker-5b8f7c9d6-lt4rp": [
    "Warning  BackOff    2m   kubelet  Back-off restarting failed container worker",
    "Normal   Pulled     4m   kubelet  Container image \"registry.example.com/worker:2.4\" already present",
    "Warning  Unhealthy  4m   kubelet  Liveness probe failed: connection refused",
  ],
};

const logs: Record<string, string> = {
  "worker-5b8f7c9d6-lt4rp": "INFO  worker starting queue=reports\nINFO  connecting to redis://redis-0.redis:6379\nERROR dial tcp 10.42.3.17:6379: connect: connection refused\nFATAL giving up after 5 attempts",
};

type Tab = "yaml" | "events" | "logs";

function statusBadge(status: Pod["status"]): string {
  return status === "Running" ? "nx-badge-green" : status === "Completed" ? "" : "nx-badge-red";
}

export default function KubeDemo({ language }: DemoProps) {
  const t = pick(language, copy);
  const { push: pushToast, view: toastView } = useToasts(language);
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<Pod | null>(pods[2]);
  const [mobileView, setMobileView] = useState<"list" | "detail">("list");
  const [tab, setTab] = useState<Tab>("events");
  const [confirming, setConfirming] = useState<string | null>(null);
  const rows = pods.filter((pod) => pod.name.includes(filter.trim()));

  return <div className="nx-pane demo-kube" data-mobile-view={selected ? mobileView : "list"}>
    <div className="demo-kube-overview demo-hscroll">
      <table className="nx-table">
        <caption className="demo-sr">{t.overview}</caption>
        <thead><tr>{t.clusterColumns.map((column) => <th key={column}>{column}</th>)}</tr></thead>
        <tbody>{clusters.map((cluster) => <tr key={cluster.name}>
          <td className="demo-nowrap"><IconLayers size={12} /> {cluster.name}{cluster.production && <span className="nx-badge nx-badge-red demo-gap">{t.production}</span>}</td>
          <td><span className="nx-badge nx-badge-green"><span className="nx-dot" />{t.reachable}</span></td>
          <td className="nx-mono">{cluster.version}</td>
          <td className="nx-mono">{cluster.nodes}</td>
          <td className="nx-mono">{cluster.notRunning}</td>
          <td className="nx-mono">{cluster.warnings > 0 ? <span className="nx-badge nx-badge-amber">{cluster.warnings}</span> : 0}</td>
        </tr>)}</tbody>
      </table>
    </div>
    <div className="nx-toolbar demo-wrap">
      <div className="nx-segment">
        <button type="button" className="nx-segment-item is-active" aria-pressed="true">{t.resources}</button>
        <button type="button" className="nx-segment-item" aria-pressed="false" onClick={() => pushToast("info", t.notInDemo)}>{t.helm}</button>
      </div>
      <span className="nx-badge nx-badge-blue">Pods</span>
      <span className="nx-hint">{t.namespace}: default</span>
      <span className="nx-spacer" />
      <input className="nx-input demo-kube-filter" placeholder={t.filter} aria-label={t.filter} value={filter} onChange={(event) => setFilter(event.target.value)} />
      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm"><IconRefresh size={13} />{t.refresh}</button>
    </div>
    <div className="demo-kube-body">
      <div className="demo-scroll demo-kube-list">
        <table className="nx-table">
          <thead><tr>
            <th>{t.columns[0]}</th>
            <th>{t.columns[1]}</th>
            <th>{t.columns[2]}</th>
            <th className="demo-hide-narrow">{t.columns[3]}</th>
            <th className="demo-hide-narrow">{t.columns[4]}</th>
          </tr></thead>
          <tbody>{rows.map((pod) => <tr key={pod.name} className={selected?.name === pod.name ? "is-selected" : undefined}>
            <td><button type="button" className="demo-row-button demo-truncate" aria-pressed={selected?.name === pod.name} onClick={() => { setSelected(pod); setMobileView("detail"); }}>{pod.name}</button></td>
            <td className="nx-mono">{pod.ready}</td>
            <td><span className={`nx-badge ${statusBadge(pod.status)}`}>{pod.status}</span></td>
            <td className="nx-mono demo-hide-narrow">{pod.restarts}</td>
            <td className="nx-mono demo-hide-narrow">{pod.age}</td>
          </tr>)}</tbody>
        </table>
      </div>
      {selected && <div className="demo-kube-detail">
        <div className="nx-toolbar demo-wrap">
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm demo-kube-back" onClick={() => setMobileView("list")}><IconArrowLeft size={13} />{t.back}</button>
          <span className="nx-toolbar-title demo-truncate">{selected.name}</span>
          <span className="nx-spacer" />
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => setConfirming(selected.name.split("-")[0])}><IconRestart size={12} />{t.restart}</button>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => pushToast("info", t.notInDemo)}>{t.scale}</button>
          <button type="button" className="nx-btn nx-btn-danger nx-btn-sm" aria-disabled="true" title={t.denied} aria-label={`${t.remove} (${t.denied})`} onClick={() => pushToast("info", t.denied)}><IconTrash size={12} />{t.remove}</button>
          <button type="button" className="nx-icon-btn nx-icon-btn-sm demo-hide-narrow" aria-label={t.close} onClick={() => { setSelected(null); setMobileView("list"); }}><IconClose size={12} /></button>
        </div>
        <div className="nx-toolbar">
          <div className="demo-mini-tabs" role="group">
            {(Object.keys(t.tabs) as Tab[]).map((id) => <button key={id} type="button" className={tab === id ? "is-active" : undefined} aria-pressed={tab === id} onClick={() => setTab(id)}>{t.tabs[id]}</button>)}
            <button type="button" onClick={() => pushToast("info", t.notInDemo)}><IconTerminal size={11} /> {t.shell}</button>
          </div>
          {selected.status === "CrashLoopBackOff" && <span className="nx-badge nx-badge-amber"><IconActivity size={11} />BackOff</span>}
        </div>
        <pre className="demo-log" aria-label={t.tabs[tab]}>
          {tab === "yaml" ? yaml(selected) : tab === "events" ? (events[selected.name] ?? [t.noEvents]).join("\n") : (logs[selected.name] ?? "INFO  ready")}
        </pre>
      </div>}
    </div>
    {confirming && <ConfirmDialog
      title={t.confirm}
      message={t.restartConfirm(confirming)}
      cancel={t.cancel}
      ok={t.ok}
      onClose={(ok) => {
        const name = confirming;
        setConfirming(null);
        if (ok) pushToast("success", t.restarted(name));
      }}
    />}
    {toastView}
  </div>;
}
