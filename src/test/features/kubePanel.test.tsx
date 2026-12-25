/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, deferred, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";
import type { KubeStreamEvent } from "../../ipc/kubeApi";
import type { KubeSignInEvent } from "../../ipc/events";

const mocks = vi.hoisted(() => ({
  info: vi.fn(),
  namespaces: vi.fn(),
  list: vi.fn(),
  watch: vi.fn(),
  access: vi.fn(),
  get: vi.fn(),
  containers: vi.fn(),
  logs: vi.fn(),
  events: vi.fn(),
  delete: vi.fn(),
  scale: vi.fn(),
  restart: vi.fn(),
  replicas: vi.fn(),
  approveExecPlugin: vi.fn(),
  ask: vi.fn(),
  promptText: vi.fn(),
  toast: vi.fn(),
  closeWatch: vi.fn(),
  helmReleases: vi.fn(),
  signIn: { handler: null as ((event: KubeSignInEvent) => void) | null },
}));
vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    listenEvent: async (topic: string, handler: (event: KubeSignInEvent) => void) => {
      if (topic === actual.EVENTS.kubeSignIn) mocks.signIn.handler = handler;
      return () => undefined;
    },
  };
});
vi.mock("../../ipc/kubeApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/kubeApi")>();
  return {
    ...actual,
    kubeApi: {
      info: mocks.info,
      namespaces: mocks.namespaces,
      list: mocks.list,
      watch: mocks.watch,
      access: mocks.access,
      get: mocks.get,
      containers: mocks.containers,
      logs: mocks.logs,
      events: mocks.events,
      delete: mocks.delete,
      scale: mocks.scale,
      restart: mocks.restart,
      replicas: mocks.replicas,
      approveExecPlugin: mocks.approveExecPlugin,
      helmReleases: mocks.helmReleases,
    },
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask, promptText: mocks.promptText };
});
vi.mock("../../features/production/productionSettings", () => ({ useAssetProductionClassification: () => null }));

import { KubePanel } from "../../features/kube/KubePanel";
import { requestKubeConnect, requestKubeFocus, useKubeConnect, useKubeFocus } from "../../features/kube/kubeFocus";
import { useUi } from "../../app/store";

const PODS = { group: "", version: "v1", resource: "pods", kind: "Pod", namespaced: true, verbs: ["list", "watch", "delete"], shortNames: ["po"] };
const DEPLOYMENTS = { group: "apps", version: "v1", resource: "deployments", kind: "Deployment", namespaced: true, verbs: ["list", "watch", "patch"], shortNames: ["deploy"] };
const COLUMNS = [
  { name: "Name", type: "string", format: "name", description: "", priority: 0 },
  { name: "Status", type: "string", format: "", description: "", priority: 0 },
  { name: "Node", type: "string", format: "", description: "", priority: 1 },
];

function row(name: string, status: string) {
  return { uid: `uid-${name}`, name, namespace: "apps", cells: [name, status, "node-1"] };
}

let mounted: MountedView | undefined;
let emit: (event: KubeStreamEvent) => void = () => undefined;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.info.mockResolvedValue({ server: "https://k:6443", version: "v1.31.0", defaultNamespace: "apps", resources: [DEPLOYMENTS, PODS], partialErrors: [] });
  mocks.namespaces.mockResolvedValue(["apps", "kube-system"]);
  mocks.list.mockResolvedValue({ columns: COLUMNS, rows: [row("web-1", "Running")], resourceVersion: "10", truncated: false });
  mocks.watch.mockImplementation(async (_request: unknown, onEvent: (event: KubeStreamEvent) => void) => {
    emit = onEvent;
    return { streamId: "w1", close: mocks.closeWatch };
  });
  mocks.access.mockResolvedValue({ delete: true, patch: true, scale: true, exec: true, logs: true, checked: true });
  mocks.get.mockResolvedValue("kind: Pod\n");
  mocks.events.mockResolvedValue([]);
  mocks.ask.mockResolvedValue(true);
  useUi.setState({ pushToast: mocks.toast });
  useKubeFocus.setState({ requests: {} });
  useKubeConnect.setState({ requests: {} });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountPanel(visible = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(createElement(QueryClientProvider, { client }, createElement(KubePanel, { assetId: "k-1", visible })));
  return client;
}

function tableText(): string {
  return mounted!.container.querySelector('[data-testid="kube-table"]')?.textContent ?? "";
}

function selectRow(name: string) {
  const target = [...mounted!.container.querySelectorAll("tbody tr")].find((element) => element.textContent?.includes(name));
  if (!target) throw new Error(`row ${name} not found`);
  click(target);
}

const UNCONFIRMED = { code: "connection_unconfirmed", message: "Nobody has connected to \"k\" here with its present settings. Connect to it once by hand; after that NexTerm may connect to it on its own", detail: { assetId: "k-1", name: "k" } };

describe("KubePanel", () => {
  it("connects by hand when the user opened the cluster, and not when the tab only came back", async () => {
    requestKubeConnect("k-1");
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    expect(mocks.info.mock.calls).toEqual([["k-1", false, true]]);
    mounted!.unmount();

    mocks.info.mockClear();
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    expect(mocks.info.mock.calls).toEqual([["k-1", false, false]]);
  });

  it("waits with a Connect button on a cluster nobody opened here, and connects when it is pressed", async () => {
    mocks.info.mockImplementation(async (_id: string, _refresh: boolean, connect: boolean) => {
      if (!connect) throw UNCONFIRMED;
      return { server: "https://k:6443", version: "v1.31.0", defaultNamespace: "apps", resources: [PODS], partialErrors: [] };
    });
    mountPanel();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Nobody has connected"));
    expect(mocks.list).not.toHaveBeenCalled();
    clickButton(mounted!.container, "Connect");
    await flushUntil(() => tableText().includes("web-1"));
  });

  it("shows the same button when the cluster changes under an open tab, and lists again after connecting", async () => {
    mocks.list.mockRejectedValueOnce(UNCONFIRMED);
    mountPanel();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Nobody has connected"));
    clickButton(mounted!.container, "Connect");
    await flushUntil(() => tableText().includes("web-1"));
    expect(mocks.info.mock.lastCall).toEqual(["k-1", false, true]);
  });

  it("renders the server-side table columns and follows the watch", async () => {
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    expect(mocks.list).toHaveBeenCalledWith("k-1", { group: "", version: "v1", resource: "pods" }, "apps");
    expect(tableText()).toContain("Running");
    // Columns the server marks as wide output are not shown.
    expect(tableText()).not.toContain("Node");
    await flushUntil(() => mocks.watch.mock.calls.length === 1);
    expect(mocks.watch.mock.calls[0]![0]).toMatchObject({ assetId: "k-1", namespace: "apps", resourceVersion: "10" });

    act(() => emit({ type: "MODIFIED", rows: [row("web-1", "CrashLoopBackOff")] }));
    act(() => emit({ type: "ADDED", rows: [row("web-2", "Pending")] }));
    expect(tableText()).toContain("CrashLoopBackOff");
    expect(tableText()).toContain("web-2");
    act(() => emit({ type: "DELETED", rows: [row("web-1", "")] }));
    expect(tableText()).not.toContain("web-1");
  });

  it("switches to the Helm releases of the namespace and stops watching the list", async () => {
    mocks.helmReleases.mockResolvedValue({ releases: [{ name: "shop", namespace: "apps", revision: 2, status: "deployed", chart: "shop", chartVersion: "0.2.0", driver: "secret" }] });
    mountPanel();
    await flushUntil(() => mocks.watch.mock.calls.length === 1);
    clickButton(mounted!.container, "Helm releases");
    await flushUntil(() => (mounted!.container.querySelector('[data-testid="kube-helm-table"]')?.textContent ?? "").includes("0.2.0"));
    expect(mocks.helmReleases).toHaveBeenCalledWith("k-1", "apps");
    expect(mocks.closeWatch).toHaveBeenCalledTimes(1);
    expect(mounted!.container.querySelector('[data-testid="kube-table"]')).toBeNull();
    clickButton(mounted!.container, "Resources");
    await flushUntil(() => tableText().includes("web-1"));
  });

  it("watches only the visible list", async () => {
    mountPanel();
    await flushUntil(() => mocks.watch.mock.calls.length === 1);
    chooseSelectOption(mounted!.container, "Namespace", "kube-system");
    await flushUntil(() => mocks.watch.mock.calls.length === 2);
    expect(mocks.closeWatch).toHaveBeenCalledTimes(1);
    expect(mocks.list).toHaveBeenLastCalledWith("k-1", { group: "", version: "v1", resource: "pods" }, "kube-system");
  });

  it("brings the details of a chosen row into view, once per row", async () => {
    const scrolled = vi.fn();
    const original = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = scrolled;
    try {
      mountPanel();
      await flushUntil(() => tableText().includes("web-1") && mocks.watch.mock.calls.length === 1);
      expect(scrolled).not.toHaveBeenCalled();
      selectRow("web-1");
      expect(scrolled).toHaveBeenCalledTimes(1);
      expect((scrolled.mock.contexts[0] as HTMLElement).querySelector('[aria-label="Close details"]')).not.toBeNull();
      // A watch update of the open row must not move the page under the reader.
      act(() => emit({ type: "MODIFIED", rows: [row("web-1", "Pending")] }));
      expect(tableText()).toContain("Pending");
      expect(scrolled).toHaveBeenCalledTimes(1);
    } finally {
      Element.prototype.scrollIntoView = original;
    }
  });

  it("filters rows by name", async () => {
    mocks.list.mockResolvedValue({ columns: COLUMNS, rows: [row("web-1", "Running"), row("db-1", "Running")], resourceVersion: "1", truncated: false });
    mountPanel();
    await flushUntil(() => tableText().includes("db-1"));
    setInputValue(mounted!.container.querySelector('input[aria-label="Filter by name"]') as HTMLInputElement, "db");
    expect(tableText()).toContain("db-1");
    expect(tableText()).not.toContain("web-1");
  });

  it("deletes after confirming and retries with the typed production confirmation", async () => {
    mocks.delete
      .mockRejectedValueOnce({
        code: "needs_confirm",
        detail: {
          kind: "kube_production_confirmation",
          targetSetHash: "a".repeat(64),
          commandHash: "b".repeat(64),
          requiredEnvironmentNames: ["production"],
          productionTargets: [{ sessionId: "k-1", sessionName: "prod", environment: "production", assetId: "k-1" }],
        },
      })
      .mockResolvedValueOnce(undefined);
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    selectRow("web-1");
    await flushUntil(() => mounted!.container.textContent?.includes("kind: Pod") === true);
    clickButton(mounted!.container, "Delete");
    await flushUntil(() => mocks.delete.mock.calls.length === 1);
    expect(mocks.ask).toHaveBeenCalledOnce();
    expect(mocks.delete.mock.calls[0]).toEqual(["k-1", { group: "", version: "v1", resource: "pods" }, "apps", "web-1", undefined]);

    await flushUntil(() => document.body.querySelector('input[aria-label="Enter the environment name prod"]') !== null);
    const input = document.body.querySelector<HTMLInputElement>('input[aria-label="Enter the environment name prod"]')!;
    setInputValue(input, "production");
    const confirm = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("Confirm run"))!;
    expect(confirm.disabled).toBe(false);
    click(confirm);
    await flushUntil(() => mocks.delete.mock.calls.length === 2);
    expect(mocks.delete.mock.calls[1]![4]).toEqual({
      confirmed: true,
      targetSetHash: "a".repeat(64),
      commandHash: "b".repeat(64),
      environmentNames: ["production"],
    });
    await flushUntil(() => mocks.toast.mock.calls.some(([kind]) => kind === "success"));
  });

  it("disables the actions the cluster permissions deny", async () => {
    mocks.access.mockResolvedValue({ delete: false, patch: true, scale: true, exec: true, logs: true, checked: true });
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    selectRow("web-1");
    await flushUntil(() => mounted!.container.textContent?.includes("kind: Pod") === true);
    const remove = [...mounted!.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "Delete")!;
    expect(remove.disabled).toBe(true);
    expect(remove.dataset.disabledReason).toBe("Your cluster permissions do not allow this");
    expect(mocks.delete).not.toHaveBeenCalled();
  });

  it("moves over the detail tabs without opening them and keeps a tab stop when the open one is taken away", async () => {
    mocks.containers.mockResolvedValue({ containers: ["app"] });
    mocks.logs.mockResolvedValue({ streamId: "l1", close: vi.fn() });
    const client = mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    selectRow("web-1");
    await flushUntil(() => mounted!.container.textContent?.includes("kind: Pod") === true);
    const tabs = () => [...mounted!.container.querySelectorAll<HTMLButtonElement>('[role="tab"]')].slice(-4);
    const stops = () => tabs().filter((tab) => tab.tabIndex === 0).map((tab) => tab.textContent);
    tabs()[0]!.focus();
    for (const key of ["ArrowRight", "ArrowRight"]) act(() => { document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })); });
    expect(document.activeElement?.textContent).toBe("Logs");
    expect(mocks.containers).not.toHaveBeenCalled();
    expect(stops()).toEqual(["YAML"]);

    click(tabs()[2]!);
    expect(stops()).toEqual(["Logs"]);
    mocks.access.mockResolvedValue({ delete: true, patch: true, scale: true, exec: true, logs: false, checked: true });
    await act(async () => { await client.invalidateQueries({ queryKey: ["kube-access"] }); });
    await flushUntil(() => tabs()[2]!.disabled);
    expect(stops()).toEqual(["YAML"]);
  });

  it("scales a deployment to the entered replica count", async () => {
    mocks.replicas.mockResolvedValue(2);
    mocks.promptText.mockResolvedValue("3");
    mocks.scale.mockResolvedValue(undefined);
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    chooseSelectOption(mounted!.container, "Resource kind", "Deployment");
    await flushUntil(() => mocks.watch.mock.calls.length === 2 && tableText().includes("web-1"));
    expect(mocks.list).toHaveBeenLastCalledWith("k-1", { group: "apps", version: "v1", resource: "deployments" }, "apps");
    selectRow("web-1");
    await flushUntil(() => mounted!.container.textContent?.includes("kind: Pod") === true);
    clickButton(mounted!.container, "Scale replicas");
    await flushUntil(() => mocks.scale.mock.calls.length === 1);
    expect(mocks.scale.mock.calls[0]).toEqual(["k-1", { group: "apps", version: "v1", resource: "deployments" }, "apps", "web-1", 3, undefined]);
    // The prompt starts from the current replica count, and scaling up needs no extra confirmation.
    expect(mocks.promptText).toHaveBeenCalledWith("Replicas for web-1", "2");
    expect(mocks.ask).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.some(([kind]) => kind === "success"));
  });

  it("confirms before scaling down and does nothing when declined", async () => {
    mocks.replicas.mockResolvedValue(3);
    mocks.promptText.mockResolvedValue("0");
    mocks.ask.mockResolvedValue(false);
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    chooseSelectOption(mounted!.container, "Resource kind", "Deployment");
    await flushUntil(() => mocks.watch.mock.calls.length === 2 && tableText().includes("web-1"));
    selectRow("web-1");
    await flushUntil(() => mounted!.container.textContent?.includes("kind: Pod") === true);
    clickButton(mounted!.container, "Scale replicas");
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    expect(String(mocks.ask.mock.calls[0]![0])).toContain("All of its pods will be stopped");
    await flushUntil(() => true);
    expect(mocks.scale).not.toHaveBeenCalled();
  });

  it("asks once per computer before running a kubeconfig exec plugin", async () => {
    mocks.info.mockRejectedValueOnce({
      code: "needs_confirm",
      message: "allow",
      detail: { kind: "kube_exec_plugin_approval", plugin: { command: "aws", args: ["eks", "get-token"], hash: "h" } },
    });
    mocks.approveExecPlugin.mockResolvedValue({ command: "aws", args: ["eks", "get-token"], hash: "h" });
    mountPanel();
    await flushUntil(() => mounted!.container.querySelector('[data-testid="kube-exec-plugin"]') !== null);
    expect(mounted!.container.querySelector('[data-testid="kube-exec-plugin"] pre')?.textContent).toBe("aws eks get-token");
    // A plugin without kubeconfig environment shows no environment block.
    expect(mounted!.container.querySelector('[data-testid="kube-exec-plugin-env"]')).toBeNull();
    expect(mocks.list).not.toHaveBeenCalled();
    clickButton(mounted!.container, "Allow on this computer");
    await flushUntil(() => tableText().includes("web-1"));
    expect(mocks.approveExecPlugin).toHaveBeenCalledWith("aws", ["eks", "get-token"], []);
  });

  it("shows and approves the environment a kubeconfig exec plugin runs with", async () => {
    const env = ["AWS_PROFILE=prod", "PATH=/opt/aws/bin"];
    mocks.info.mockRejectedValueOnce({
      code: "needs_confirm",
      message: "allow",
      detail: { kind: "kube_exec_plugin_approval", plugin: { command: "aws", args: ["eks", "get-token"], env, hash: "h" } },
    });
    mocks.approveExecPlugin.mockResolvedValue({ command: "aws", args: ["eks", "get-token"], env, hash: "h" });
    mountPanel();
    await flushUntil(() => mounted!.container.querySelector('[data-testid="kube-exec-plugin-env"]') !== null);
    expect(mounted!.container.querySelector('[data-testid="kube-exec-plugin-env"]')?.textContent).toBe("AWS_PROFILE=prod\nPATH=/opt/aws/bin");
    clickButton(mounted!.container, "Allow on this computer");
    await flushUntil(() => tableText().includes("web-1"));
    expect(mocks.approveExecPlugin).toHaveBeenCalledWith("aws", ["eks", "get-token"], env);
  });

  it("retries a failed list with growing delays and shows it is retrying", async () => {
    vi.useFakeTimers();
    mocks.list.mockRejectedValueOnce(new Error("unreachable")).mockRejectedValueOnce(new Error("unreachable"));
    mountPanel();
    await flushUntil(() => mounted!.container.querySelector('[data-testid="kube-retrying"]') !== null);
    expect(mocks.list).toHaveBeenCalledTimes(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });
    await flushUntil(() => mocks.list.mock.calls.length === 2);
    // The second failure waits twice as long.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(mocks.list).toHaveBeenCalledTimes(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    await flushUntil(() => tableText().includes("web-1"));
    expect(mocks.list).toHaveBeenCalledTimes(3);
    expect(mounted!.container.querySelector('[data-testid="kube-retrying"]')).toBeNull();
  });

  it("shows what a credential plugin prints while it waits for a sign-in", async () => {
    const info = deferred<unknown>();
    mocks.info.mockReturnValueOnce(info.promise);
    mountPanel();
    const prompt = () => mounted!.container.querySelector('[data-testid="kube-sign-in"]');
    const output = "Open https://login.example/device and enter ABCD-1234 <b>now</b>";
    act(() => mocks.signIn.handler!({ assetIds: ["other"], command: "aws", output }));
    expect(prompt()).toBeNull();
    act(() => mocks.signIn.handler!({ assetIds: ["other", "k-1"], command: "aws", output }));
    expect(prompt()?.querySelector("pre")?.textContent).toBe(output);
    expect(prompt()?.querySelector("a")).toBeNull();
    act(() => mocks.signIn.handler!({ assetIds: ["k-1"], command: "aws", done: true }));
    expect(prompt()).toBeNull();
    info.reject({
      code: "io",
      message: "The Kubernetes credential plugin aws failed with exit code 255. Error output: SSO session expired (HTTP 401)\nRun aws sso login",
      detail: { kind: "kube_exec_plugin_failure" },
    });
    await flushUntil(() => mounted!.container.textContent?.includes("Run aws sso login") === true);
    expect(mounted!.container.textContent).toContain("SSO session expired (HTTP 401)");
  });

  it("does not start a sign-in again by itself after it timed out", async () => {
    vi.useFakeTimers();
    mocks.list.mockRejectedValueOnce({
      code: "timeout",
      message: "The Kubernetes credential plugin aws did not finish in time and was stopped; reconnect to sign in again",
      detail: { kind: "kube_exec_plugin_failure" },
    });
    mountPanel();
    await flushUntil(() => mounted!.container.textContent?.includes("did not finish in time") === true);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(mocks.list).toHaveBeenCalledTimes(1);
    clickButton(mounted!.container, "Refresh");
    await flushUntil(() => tableText().includes("web-1"));
  });

  it("shows the connection error with a retry", async () => {
    mocks.info.mockRejectedValueOnce(new Error("The cluster refused the credential"));
    mountPanel();
    await flushUntil(() => mounted!.container.textContent?.includes("refused the credential") === true);
    expect(mocks.list).not.toHaveBeenCalled();
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => tableText().includes("web-1"));
  });

  it("opens an object a search asked for: its kind, namespace and details", async () => {
    mocks.list.mockImplementation(async (_asset: string, resource: { resource: string }, namespace: string) => ({
      columns: COLUMNS,
      rows: resource.resource === "deployments" && namespace === "shop" ? [{ uid: "uid-api", name: "api", namespace: "shop", cells: ["api", "Ready"] }] : [row("web-1", "Running")],
      resourceVersion: "10",
      truncated: false,
    }));
    requestKubeFocus("k-1", { resource: { group: "apps", version: "v1", resource: "deployments" }, namespace: "shop", name: "api" });
    mountPanel();
    await flushUntil(() => mounted!.container.querySelector('[data-testid="kube-yaml"]') !== null);
    expect(mocks.list).toHaveBeenCalledWith("k-1", { group: "apps", version: "v1", resource: "deployments" }, "shop");
    expect(mocks.get).toHaveBeenCalledWith("k-1", { group: "apps", version: "v1", resource: "deployments" }, "shop", "api");
    expect(mounted!.container.querySelector('tr[aria-selected="true"]')?.textContent).toContain("api");
    expect(useKubeFocus.getState().requests).toEqual({});
  });

  it("leaves the Helm view for a search hit on an open tab and reports an object it cannot find", async () => {
    mocks.helmReleases.mockResolvedValue({ releases: [] });
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    clickButton(mounted!.container, "Helm releases");
    await flushUntil(() => mocks.helmReleases.mock.calls.length === 1);

    // The hit was created after the list the Helm view left behind, so only a fresh list finds it.
    mocks.list.mockResolvedValue({ columns: COLUMNS, rows: [row("web-1", "Running"), row("web-2", "Pending")], resourceVersion: "11", truncated: false });
    act(() => {
      requestKubeFocus("k-1", { resource: { group: "", version: "v1", resource: "pods" }, namespace: "apps", name: "web-2" });
    });
    await flushUntil(() => mounted!.container.querySelector('tr[aria-selected="true"]') !== null);
    expect(mounted!.container.querySelector('tr[aria-selected="true"]')?.textContent).toContain("web-2");
    expect(mocks.toast.mock.calls.some(([kind]) => kind === "info")).toBe(false);

    act(() => {
      requestKubeFocus("k-1", { resource: { group: "", version: "v1", resource: "pods" }, namespace: "apps", name: "gone" });
    });
    await flushUntil(() => mocks.toast.mock.calls.some(([kind]) => kind === "info"));
    expect(mocks.toast.mock.calls.find(([kind]) => kind === "info")![1]).toContain("gone");
  });

  it("waits for a hidden tab to list again before opening a search hit", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const render = (visible: boolean) => createElement(QueryClientProvider, { client }, createElement(KubePanel, { assetId: "k-1", visible }));
    mounted = mount(render(true));
    await flushUntil(() => tableText().includes("web-1"));
    act(() => mounted!.root.render(render(false)));
    mocks.list.mockResolvedValue({ columns: COLUMNS, rows: [row("web-1", "Running"), row("web-3", "Running")], resourceVersion: "12", truncated: false });
    act(() => {
      requestKubeFocus("k-1", { resource: { group: "", version: "v1", resource: "pods" }, namespace: "apps", name: "web-3" });
    });
    await act(async () => undefined);
    expect(mocks.toast.mock.calls.some(([kind]) => kind === "info")).toBe(false);
    act(() => mounted!.root.render(render(true)));
    await flushUntil(() => mounted!.container.querySelector('tr[aria-selected="true"]')?.textContent?.includes("web-3") === true);
    expect(mocks.toast.mock.calls.some(([kind]) => kind === "info")).toBe(false);
  });

  it("drops a search hit when the user picks another kind before its list arrives", async () => {
    const first = deferred<unknown>();
    let deploymentLists = 0;
    mocks.list.mockImplementation(async (_asset: string, resource: { resource: string }) => {
      if (resource.resource !== "deployments") return { columns: COLUMNS, rows: [row("web-1", "Running")], resourceVersion: "10", truncated: false };
      deploymentLists += 1;
      if (deploymentLists === 1) return first.promise;
      return { columns: COLUMNS, rows: [{ uid: "uid-api", name: "api", namespace: "apps", cells: ["api", "Ready"] }], resourceVersion: "10", truncated: false };
    });
    requestKubeFocus("k-1", { resource: { group: "apps", version: "v1", resource: "deployments" }, namespace: "apps", name: "api" });
    mountPanel();
    await flushUntil(() => deploymentLists === 1);
    chooseSelectOption(mounted!.container, "Resource kind", "Pod");
    await flushUntil(() => tableText().includes("web-1"));
    chooseSelectOption(mounted!.container, "Resource kind", "Deployment");
    await flushUntil(() => tableText().includes("api"));
    await act(async () => undefined);
    expect(mounted!.container.querySelector('tr[aria-selected="true"]')).toBeNull();
    expect(mocks.toast.mock.calls.some(([kind]) => kind === "info")).toBe(false);
    await act(async () => first.resolve({ columns: COLUMNS, rows: [], resourceVersion: "1", truncated: false }));
  });

  it("drops a search hit when the user picks another namespace before its list arrives", async () => {
    const first = deferred<unknown>();
    let calls = 0;
    mocks.list.mockImplementation(async (_asset: string, _resource: unknown, namespace: string) => {
      calls += 1;
      if (calls === 1) return first.promise;
      return { columns: COLUMNS, rows: [{ uid: `uid-${namespace}`, name: `web-${namespace}`, namespace, cells: [`web-${namespace}`, "Running"] }], resourceVersion: "10", truncated: false };
    });
    requestKubeFocus("k-1", { resource: { group: "", version: "v1", resource: "pods" }, namespace: "apps", name: "web-apps" });
    mountPanel();
    await flushUntil(() => calls === 1);
    chooseSelectOption(mounted!.container, "Namespace", "kube-system");
    await flushUntil(() => tableText().includes("web-kube-system"));
    chooseSelectOption(mounted!.container, "Namespace", "apps");
    await flushUntil(() => tableText().includes("web-apps"));
    await act(async () => undefined);
    expect(mounted!.container.querySelector('tr[aria-selected="true"]')).toBeNull();
    await act(async () => first.resolve({ columns: COLUMNS, rows: [], resourceVersion: "1", truncated: false }));
  });
});
