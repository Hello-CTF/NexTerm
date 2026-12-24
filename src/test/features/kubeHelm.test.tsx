/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  helmReleases: vi.fn(),
  helmHistory: vi.fn(),
  helmRelease: vi.fn(),
  helmUninstallPlan: vi.fn(),
  helmUninstall: vi.fn(),
  toast: vi.fn(),
  mergeViews: [] as { a: { doc: string }; b: { doc: string }; destroyed: boolean }[],
}));
vi.mock("../../ipc/kubeApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/kubeApi")>();
  return {
    ...actual,
    kubeApi: {
      helmReleases: mocks.helmReleases,
      helmHistory: mocks.helmHistory,
      helmRelease: mocks.helmRelease,
      helmUninstallPlan: mocks.helmUninstallPlan,
      helmUninstall: mocks.helmUninstall,
    },
  };
});
vi.mock("@codemirror/merge", () => ({
  MergeView: class {
    record: { a: { doc: string }; b: { doc: string }; destroyed: boolean };
    constructor(config: { a: { doc: string }; b: { doc: string } }) {
      this.record = { a: config.a, b: config.b, destroyed: false };
      mocks.mergeViews.push(this.record);
    }
    destroy() {
      this.record.destroyed = true;
    }
  },
}));

import { KubeHelm } from "../../features/kube/KubeHelm";
import { handleAndroidBack } from "../../app/androidBack";
import { useUi } from "../../app/store";

const WEB = { name: "web", namespace: "apps", revision: 3, status: "deployed", chart: "web", chartVersion: "1.3.0", appVersion: "2.0", updated: "2026-01-03T00:00:00Z", driver: "secret" };
const BROKEN = { name: "boom", namespace: "apps", revision: 1, status: "failed", chart: "", chartVersion: "", driver: "secret", error: "release is larger than 32 MiB when decompressed" };

function detail(revision: number) {
  return {
    ...WEB,
    revision,
    values: `replicas: ${revision}\npassword: <redacted>\n`,
    computedValues: `image: nginx\nreplicas: ${revision}\n`,
    manifest: `---\nkind: Deployment\nspec:\n  replicas: ${revision}\n`,
    notes: revision === 3 ? "Visit https://admin:<redacted>@web" : "",
  };
}

const PLAN = {
  release: "web",
  namespace: "apps",
  revision: 3,
  delete: [
    { apiVersion: "v1", kind: "Service", namespace: "apps", name: "web" },
    { apiVersion: "apps/v1", kind: "Deployment", namespace: "apps", name: "web" },
    { apiVersion: "gone.io/v1", kind: "Gadget", name: "g", unserved: true },
  ],
  keep: [{ apiVersion: "v1", kind: "Secret", namespace: "apps", name: "web-keep" }],
  storage: ["secret/sh.helm.release.v1.web.v1", "secret/sh.helm.release.v1.web.v3"],
  digest: "digest-1",
};

let mounted: MountedView | undefined;
const challengeHandler = vi.fn();

beforeEach(() => {
  vi.resetAllMocks();
  mocks.mergeViews.length = 0;
  document.body.replaceChildren();
  mocks.helmReleases.mockResolvedValue({ releases: [BROKEN, WEB], warnings: ["Releases stored in ConfigMaps could not be read: forbidden"], truncated: false });
  mocks.helmHistory.mockResolvedValue([
    { ...WEB, revision: 3, description: "Upgrade complete" },
    { ...WEB, revision: 2, status: "superseded" },
    { ...WEB, revision: 1, status: "superseded" },
  ]);
  mocks.helmRelease.mockImplementation(async (_asset: string, _ns: string, _name: string, revision = 0) => detail(revision || 3));
  mocks.helmUninstallPlan.mockResolvedValue(PLAN);
  mocks.helmUninstall.mockResolvedValue({ deleted: ["Service apps/web"], storageDeleted: true });
  useUi.setState({ pushToast: mocks.toast });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountHelm(namespace = "") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(createElement(QueryClientProvider, { client }, createElement(KubeHelm, { assetId: "k-1", namespace, onProductionChallenge: challengeHandler })));
}

const text = () => document.body.textContent ?? "";
const byTestId = (id: string) => document.body.querySelector(`[data-testid="${id}"]`);

async function selectWeb() {
  await flushUntil(() => (byTestId("kube-helm-table")?.textContent ?? "").includes("1.3.0"));
  const row = [...mounted!.container.querySelectorAll("tbody tr")].find((element) => element.textContent?.startsWith("web"));
  click(row!);
  await flushUntil(() => byTestId("kube-helm-values") !== null);
}

function tab(label: string) {
  const button = [...document.body.querySelectorAll('[role="tab"]')].find((element) => element.textContent === label);
  click(button!);
}

describe("KubeHelm", () => {
  it("lists releases with their chart, revision and status, and shows unreadable ones and warnings", async () => {
    mountHelm("apps");
    await flushUntil(() => (byTestId("kube-helm-table")?.textContent ?? "").includes("web"));
    expect(mocks.helmReleases).toHaveBeenCalledWith("k-1", "apps");
    const table = byTestId("kube-helm-table")!.textContent ?? "";
    for (const part of ["web", "apps", "1.3.0", "2.0", "deployed", "2026-01-03T00:00:00Z", "larger than 32 MiB"]) expect(table).toContain(part);
    expect(text()).toContain("ConfigMaps could not be read");
    setInputValue(mounted!.container.querySelector('input[aria-label="Filter releases"]') as HTMLInputElement, "boo");
    expect(byTestId("kube-helm-table")!.textContent).not.toContain("1.3.0");
  });

  it("shows values, computed values, manifest, notes and history of a release", async () => {
    mountHelm();
    await selectWeb();
    expect(mocks.helmRelease).toHaveBeenCalledWith("k-1", "apps", "web");
    expect(byTestId("kube-helm-values")!.textContent).toContain("password: <redacted>");
    expect(text()).toContain("use the helm CLI");
    tab("Computed values");
    expect(byTestId("kube-helm-computed")!.textContent).toContain("image: nginx");
    tab("Manifest");
    expect(byTestId("kube-helm-manifest")!.textContent).toContain("kind: Deployment");
    tab("Notes");
    expect(byTestId("kube-helm-notes")!.textContent).toContain("<redacted>");
    tab("History");
    await flushUntil(() => byTestId("kube-helm-history") !== null);
    expect(byTestId("kube-helm-history")!.textContent).toContain("Upgrade complete");
    expect(byTestId("kube-helm-history")!.textContent).toContain("superseded");
  });

  it("diffs the manifests and values of two revisions", async () => {
    mountHelm();
    await selectWeb();
    tab("Diff");
    await flushUntil(() => mocks.mergeViews.length === 1);
    expect(mocks.helmRelease).toHaveBeenCalledWith("k-1", "apps", "web", 2);
    expect(mocks.mergeViews[0]!.a.doc).toContain("replicas: 2");
    expect(mocks.mergeViews[0]!.b.doc).toContain("replicas: 3");
    chooseSelectOption(document.body, "Compare", "Values");
    await flushUntil(() => mocks.mergeViews.length === 2);
    expect(mocks.mergeViews[0]!.destroyed).toBe(true);
    expect(mocks.mergeViews[1]!.a.doc).toContain("password: <redacted>");
    chooseSelectOption(document.body, "From revision", "revision 1");
    await flushUntil(() => mocks.mergeViews.length === 3);
    expect(mocks.mergeViews[2]!.a.doc).toContain("replicas: 1");
    chooseSelectOption(document.body, "To revision", "revision 1");
    await flushUntil(() => text().includes("No differences"));
  });

  it("reviews the uninstall plan and uninstalls with its digest", async () => {
    mountHelm();
    await selectWeb();
    clickButton(mounted!.container, "Uninstall");
    await flushUntil(() => byTestId("kube-helm-plan-delete") !== null);
    expect(mocks.helmUninstall).not.toHaveBeenCalled();
    const order = [...byTestId("kube-helm-plan-delete")!.querySelectorAll("li")].map((item) => item.textContent);
    expect(order).toEqual(["v1 Service apps/web", "apps/v1 Deployment apps/web", "gone.io/v1 Gadget g (kind no longer served; skipped)"]);
    expect(byTestId("kube-helm-confirm-wide")).toBeNull();
    expect(byTestId("kube-helm-plan-keep")!.textContent).toContain("Secret apps/web-keep");
    expect(byTestId("kube-helm-plan-storage")!.textContent).toContain("sh.helm.release.v1.web.v3");
    expect(text()).toContain("Hooks are not run");
    const dialog = document.body.querySelector('[role="dialog"]')!;
    clickButton(dialog, "Uninstall");
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.helmUninstall).toHaveBeenCalledWith("k-1", "apps", "web", "digest-1", false, undefined);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Uninstalled web");
    await flushUntil(() => document.body.querySelector('[role="dialog"]') === null);
    expect(mocks.helmReleases.mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it("refuses an uninstall the cluster denies and keeps the history after a failure", async () => {
    mocks.helmUninstallPlan.mockResolvedValueOnce({ ...PLAN, denied: ["Deployment apps/web"] });
    mountHelm();
    await selectWeb();
    clickButton(mounted!.container, "Uninstall");
    await flushUntil(() => byTestId("kube-helm-denied") !== null);
    const dialog = () => document.body.querySelector('[role="dialog"]')!;
    const confirm = [...dialog().querySelectorAll("button")].find((button) => button.textContent === "Uninstall")!;
    expect(confirm.disabled).toBe(true);
    clickButton(dialog(), "Cancel");
    await flushUntil(() => document.body.querySelector('[role="dialog"]') === null);

    mocks.helmUninstall.mockResolvedValueOnce({ deleted: [], failed: ["Deployment apps/web: etcd is down"], storageDeleted: false });
    clickButton(mounted!.container, "Uninstall");
    await flushUntil(() => byTestId("kube-helm-plan-delete") !== null && byTestId("kube-helm-denied") === null);
    clickButton(dialog(), "Uninstall");
    await flushUntil(() => byTestId("kube-helm-result") !== null);
    expect(byTestId("kube-helm-failed")!.textContent).toContain("etcd is down");
    expect(mocks.toast).not.toHaveBeenCalled();

    mocks.helmUninstall.mockRejectedValueOnce(new Error("The release changed since its uninstall was reviewed; review it again"));
    clickButton(dialog(), "Try again");
    await flushUntil(() => mocks.helmUninstall.mock.calls.length === 2);
    await flushUntil(() => text().includes("review it again"));
  });

  const dialog = () => document.body.querySelector('[role="dialog"]');
  const escape = () => act(() => { dialog()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })); });

  // Starts an uninstall whose outcome the test decides.
  async function startUninstall() {
    let finish!: (result: unknown) => void;
    let fail!: (cause: unknown) => void;
    mocks.helmUninstall.mockReturnValueOnce(new Promise((resolve, reject) => { finish = resolve; fail = reject; }));
    mountHelm();
    await selectWeb();
    clickButton(mounted!.container, "Uninstall");
    await flushUntil(() => byTestId("kube-helm-plan-delete") !== null);
    clickButton(dialog()!, "Uninstall");
    expect(dialog()!.textContent).toContain("The uninstall is running");
    return { finish, fail };
  }

  it("refreshes the list however the dialog of a finished uninstall is closed", async () => {
    const { finish } = await startUninstall();
    await act(async () => finish({ deleted: [], notOwned: ["ConfigMap other/shared"], storageDeleted: true }));
    await flushUntil(() => byTestId("kube-helm-not-owned") !== null);
    const listed = mocks.helmReleases.mock.calls.length;
    escape();
    await flushUntil(() => dialog() === null && mocks.helmReleases.mock.calls.length > listed);
  });

  it.each([
    ["Escape", escape],
    ["Android back", () => act(() => { expect(handleAndroidBack()).toBe(true); })],
    ["the button", () => clickButton(dialog()!, "Close")],
  ])("closes with %s while the uninstall runs, and reports what was left", async (_name, close) => {
    const { finish } = await startUninstall();
    close();
    expect(dialog()).toBeNull();
    const listed = mocks.helmReleases.mock.calls.length;
    await act(async () => finish({ deleted: [], failed: ["Deployment apps/web: i/o timeout"], notOwned: ["ConfigMap other/shared"], storageDeleted: false }));
    await flushUntil(() => mocks.helmReleases.mock.calls.length > listed);
    expect(mocks.toast).toHaveBeenCalledTimes(1);
    expect(mocks.toast.mock.calls[0]!.slice(0, 2)).toEqual(["error", "The uninstall of web did not delete everything. Left: Deployment apps/web, ConfigMap other/shared"]);
  });

  it("reports success and errors of an uninstall after the whole view is gone", async () => {
    const first = await startUninstall();
    mounted!.unmount();
    mounted = undefined;
    await act(async () => first.finish({ deleted: [], storageDeleted: true }));
    expect(mocks.toast).toHaveBeenCalledWith("success", "Uninstalled web");
    const second = await startUninstall();
    escape();
    await act(async () => second.fail(new Error("cluster unreachable")));
    await flushUntil(() => mocks.toast.mock.calls.length === 2);
    expect(mocks.toast.mock.calls[1]!.slice(0, 2)).toEqual(["error", "Uninstalling web failed: cluster unreachable"]);
  });

  it("needs a separate confirmation for objects beyond the namespace and reports objects it left", async () => {
    mocks.helmUninstallPlan.mockResolvedValueOnce({
      ...PLAN,
      wide: true,
      delete: [
        { apiVersion: "v1", kind: "Namespace", name: "team", clusterScoped: true },
        { apiVersion: "v1", kind: "ConfigMap", namespace: "other", name: "shared", outsideNamespace: true },
      ],
      foreign: [{ apiVersion: "v1", kind: "Secret", namespace: "apps", name: "taken", ownedBy: "apps/other" }],
    });
    mocks.helmUninstall.mockResolvedValueOnce({ deleted: ["Namespace team"], notOwned: ["ConfigMap other/shared"], storageDeleted: true });
    mountHelm();
    await selectWeb();
    clickButton(mounted!.container, "Uninstall");
    await flushUntil(() => byTestId("kube-helm-plan-delete") !== null);
    const order = [...byTestId("kube-helm-plan-delete")!.querySelectorAll("li")].map((item) => item.textContent);
    expect(order).toEqual(["v1 Namespace team (cluster-scoped)", "v1 ConfigMap other/shared (outside the release namespace)"]);
    expect(byTestId("kube-helm-plan-foreign")!.textContent).toContain("v1 Secret apps/taken (apps/other)");
    const dialog = () => document.body.querySelector('[role="dialog"]')!;
    const confirm = () => [...dialog().querySelectorAll("button")].find((button) => button.textContent === "Uninstall")!;
    expect(confirm().disabled).toBe(true);
    click(byTestId("kube-helm-confirm-wide")!);
    await flushUntil(() => !confirm().disabled);
    clickButton(dialog(), "Uninstall");
    await flushUntil(() => byTestId("kube-helm-not-owned") !== null);
    expect(mocks.helmUninstall).toHaveBeenCalledWith("k-1", "apps", "web", "digest-1", true, undefined);
    expect(byTestId("kube-helm-not-owned")!.textContent).toContain("ConfigMap other/shared");
    expect(text()).toContain("The release was uninstalled.");
    expect(mocks.toast).not.toHaveBeenCalled();
    expect([...dialog().querySelectorAll("button")].find((button) => button.textContent === "Try again")!.disabled).toBe(true);
    const listed = mocks.helmReleases.mock.calls.length;
    clickButton(dialog(), "Close");
    await flushUntil(() => document.body.querySelector('[role="dialog"]') === null && mocks.helmReleases.mock.calls.length > listed);
    expect(byTestId("kube-helm-release")).toBeNull();
  });

  it("flags a release whose stored record names another release", async () => {
    mocks.helmRelease.mockResolvedValueOnce({ ...detail(3), mismatch: true });
    mountHelm();
    await selectWeb();
    expect(byTestId("kube-helm-mismatch")!.textContent).toContain("cannot be uninstalled here");
    expect(text()).toContain("list and get secrets");
  });

  it("asks for the production confirmation and retries with it", async () => {
    const challenge = {
      kind: "kube_production_confirmation",
      targetSetHash: "a".repeat(64),
      commandHash: "b".repeat(64),
      requiredEnvironmentNames: ["production"],
      productionTargets: [{ sessionId: "k-1", sessionName: "prod", environment: "production", assetId: "k-1" }],
    };
    mocks.helmUninstall.mockRejectedValueOnce({ code: "needs_confirm", message: "confirm", detail: challenge });
    mountHelm();
    await selectWeb();
    clickButton(mounted!.container, "Uninstall");
    await flushUntil(() => byTestId("kube-helm-plan-delete") !== null);
    clickButton(document.body.querySelector('[role="dialog"]')!, "Uninstall");
    await flushUntil(() => challengeHandler.mock.calls.length === 1);
    const [, summary, retry] = challengeHandler.mock.calls[0]! as [unknown, string, (names: string[]) => void];
    expect(summary).toBe("helm uninstall web -n apps");
    await act(async () => retry(["production"]));
    await flushUntil(() => mocks.helmUninstall.mock.calls.length === 2);
    expect(mocks.helmUninstall.mock.calls[1]![5]).toMatchObject({ confirmed: true, targetSetHash: "a".repeat(64), commandHash: "b".repeat(64), environmentNames: ["production"] });
    await flushUntil(() => document.body.querySelector('[role="dialog"]') === null);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Uninstalled web");
    await flushUntil(() => mocks.helmReleases.mock.calls.length >= 2);
    await flush();
  });
});
