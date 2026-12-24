/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  overview: vi.fn(),
  search: vi.fn(),
  assetGet: vi.fn(),
  connectAsset: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/kubeApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/kubeApi")>();
  return { ...actual, kubeApi: { overview: mocks.overview, search: mocks.search } };
});
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, assetApi: { ...actual.assetApi, get: mocks.assetGet } };
});
vi.mock("../../app/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/store")>();
  return { ...actual, connectAsset: mocks.connectAsset };
});
vi.mock("../../features/production/productionSettings", () => ({
  useAssetProductionClassification: (assetId: string) => (assetId === "prod" ? { environment: "production", production: true } : null),
}));

import { KubeOverview } from "../../features/kube/KubeOverview";
import { KUBE_OVERVIEW_TAB_ID, kubeOverviewTab } from "../../features/kube/kubeModel";
import { useUi } from "../../app/store";
import { useKubeFocus } from "../../features/kube/kubeFocus";

const ROWS = [
  { assetId: "prod", name: "prod-eu", reachable: true, version: "v1.31.0", nodesReady: 2, nodesTotal: 3, podsNotRunning: 4, podsMore: true, warningEvents: 0 },
  { assetId: "lab", name: "lab", reachable: false, error: "The cluster did not answer in time" },
  { assetId: "edge", name: "edge", reachable: true, version: "v1.30.2", podsNotRunning: 0, warningEvents: 5, problems: ["nodes: The cluster does not allow this"] },
];

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  vi.useRealTimers();
  document.body.replaceChildren();
  mocks.overview.mockResolvedValue(ROWS);
  mocks.assetGet.mockImplementation(async (id: string) => ({ id, kind: "k8s", name: id }));
  mocks.connectAsset.mockResolvedValue({ ok: true });
  useUi.setState({ pushToast: mocks.toast });
  useKubeFocus.setState({ requests: {} });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.useRealTimers();
});

function mountOverview(visible = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const render = (isVisible: boolean) => createElement(QueryClientProvider, { client }, createElement(KubeOverview, { visible: isVisible }));
  mounted = mount(render(visible));
  return (isVisible: boolean) => act(() => mounted!.root.render(render(isVisible)));
}

function rowText(assetId: string): string {
  return mounted!.container.querySelector(`[data-testid="kube-overview-${assetId}"]`)?.textContent ?? "";
}

describe("KubeOverview", () => {
  it("shows each cluster's health, its problems and the production badge", async () => {
    mountOverview();
    await flushUntil(() => rowText("edge").includes("edge"));
    expect(mocks.overview).toHaveBeenCalledTimes(1);
    expect(rowText("prod")).toContain("Production");
    expect(rowText("prod")).toContain("2/3");
    expect(rowText("prod")).toContain("4+");
    expect(rowText("prod")).toContain("Reachable");
    expect(rowText("lab")).toContain("Unreachable");
    expect(rowText("lab")).toContain("did not answer in time");
    expect(rowText("lab")).not.toContain("Production");
    expect(rowText("edge")).toContain("—");
    expect(rowText("edge")).toContain("nodes: The cluster does not allow this");
  });

  it("offers to connect a cluster that was left out because nobody opened it here", async () => {
    mocks.overview.mockResolvedValue([{ assetId: "new", name: "new", reachable: false, unconfirmed: true, error: "Connect to it once by hand" }]);
    mountOverview();
    await flushUntil(() => rowText("new") !== "");
    expect(rowText("new")).toContain("Not read");
    expect(rowText("new")).not.toContain("Unreachable");
    clickButton(mounted!.container.querySelector<HTMLElement>('[data-testid="kube-overview-new"]')!, "Connect");
    await flushUntil(() => mocks.connectAsset.mock.calls.length === 1);
    expect(mocks.connectAsset.mock.calls[0][0]).toMatchObject({ id: "new" });
  });

  it("reads lazily, refreshes on demand and on the chosen interval while visible", async () => {
    const show = mountOverview(false);
    await act(async () => undefined);
    expect(mocks.overview).not.toHaveBeenCalled();
    show(true);
    await flushUntil(() => mocks.overview.mock.calls.length === 1);
    await flushUntil(() => rowText("prod") !== "");
    clickButton(mounted!.container, "Refresh");
    await flushUntil(() => mocks.overview.mock.calls.length === 2);

    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "setTimeout", "clearTimeout"] });
    chooseSelectOption(mounted!.container, "Refresh interval", "Every 30 s");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(mocks.overview.mock.calls.length).toBeGreaterThanOrEqual(3);
    const before = mocks.overview.mock.calls.length;
    show(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(mocks.overview.mock.calls.length).toBe(before);
  });

  it("opens a cluster's tab through the asset connection", async () => {
    mountOverview();
    await flushUntil(() => rowText("lab") !== "");
    const button = mounted!.container.querySelector('[data-testid="kube-overview-lab"] button') as HTMLButtonElement;
    click(button);
    await flushUntil(() => mocks.connectAsset.mock.calls.length === 1);
    expect(mocks.assetGet).toHaveBeenCalledWith("lab");
    expect(mocks.connectAsset.mock.calls[0]![0]).toMatchObject({ id: "lab" });

    mocks.assetGet.mockRejectedValueOnce(new Error("gone"));
    click(button);
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.toast.mock.calls[0]![0]).toBe("error");
  });

  it("shows an overview failure", async () => {
    mocks.overview.mockRejectedValue(new Error("Kubernetes clusters are not available here"));
    mountOverview();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("not available here"));
  });

  it("searches a name across clusters and reports clusters that failed", async () => {
    mocks.overview.mockResolvedValue([]);
    mocks.search.mockResolvedValue({
      matches: [{ assetId: "prod", cluster: "prod-eu", namespace: "shop", name: "web-1", resource: { group: "apps", version: "v1", resource: "deployments" } }],
      clusters: [
        { assetId: "prod", name: "prod-eu", matches: 1 },
        { assetId: "lab", name: "lab", matches: 0, error: "The cluster did not answer in time" },
      ],
      truncated: true,
    });
    mountOverview();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("No Kubernetes cluster assets"));
    const input = (label: string) => mounted!.container.querySelector(`input[aria-label="${label}"]`) as HTMLInputElement;
    setInputValue(input("Kind"), "deploy");
    setInputValue(input("Namespace"), "shop");
    setInputValue(input("Name contains"), "web");
    clickButton(mounted!.container, "Search");
    await flushUntil(() => mounted!.container.querySelector('[data-testid="kube-search-results"]') !== null);
    expect(mocks.search).toHaveBeenCalledWith({ kind: "deploy", namespace: "shop", name: "web" });
    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("web-1");
    expect(text).toContain("lab: The cluster did not answer in time");
    expect(text).toContain("Only the first matches are shown");
    click(mounted!.container.querySelector('[data-testid="kube-search-results"] button')!);
    await flushUntil(() => mocks.connectAsset.mock.calls.length === 1);
    // The cluster tab is asked to open the object the hit names.
    expect(useKubeFocus.getState().requests.prod).toMatchObject({
      resource: { group: "apps", version: "v1", resource: "deployments" },
      namespace: "shop",
      name: "web-1",
    });

    // A cluster that cannot be opened drops the request, whether the connection reports it or throws.
    mocks.connectAsset.mockResolvedValueOnce({ ok: false, canceled: true });
    click(mounted!.container.querySelector('[data-testid="kube-search-results"] button')!);
    await flushUntil(() => mocks.connectAsset.mock.calls.length === 2);
    await flushUntil(() => useKubeFocus.getState().requests.prod === undefined);
    mocks.connectAsset.mockRejectedValueOnce(new Error("jump host offline"));
    click(mounted!.container.querySelector('[data-testid="kube-search-results"] button')!);
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(useKubeFocus.getState().requests.prod).toBeUndefined();

    mocks.search.mockRejectedValueOnce(new Error("Enter a part of the name to search for"));
    clickButton(mounted!.container, "Search");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Enter a part of the name"));
    mocks.search.mockResolvedValueOnce({ matches: [], clusters: [], truncated: false });
    clickButton(mounted!.container, "Search");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("No matches"));
  });

  it("describes its tool tab", () => {
    expect(kubeOverviewTab()).toEqual({ id: KUBE_OVERVIEW_TAB_ID, kind: "kube", title: "Kubernetes overview", closable: true });
  });
});
