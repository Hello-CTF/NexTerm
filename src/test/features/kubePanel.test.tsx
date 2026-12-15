/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";
import type { KubeStreamEvent } from "../../ipc/kubeApi";

const mocks = vi.hoisted(() => ({
  info: vi.fn(),
  namespaces: vi.fn(),
  list: vi.fn(),
  watch: vi.fn(),
  access: vi.fn(),
  get: vi.fn(),
  events: vi.fn(),
  delete: vi.fn(),
  scale: vi.fn(),
  restart: vi.fn(),
  ask: vi.fn(),
  promptText: vi.fn(),
  toast: vi.fn(),
  closeWatch: vi.fn(),
}));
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
      events: mocks.events,
      delete: mocks.delete,
      scale: mocks.scale,
      restart: mocks.restart,
    },
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask, promptText: mocks.promptText };
});
vi.mock("../../features/production/productionSettings", () => ({ useAssetProductionClassification: () => null }));

import { KubePanel } from "../../features/kube/KubePanel";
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
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountPanel(visible = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(createElement(QueryClientProvider, { client }, createElement(KubePanel, { assetId: "k-1", visible })));
}

function tableText(): string {
  return mounted!.container.querySelector('[data-testid="kube-table"]')?.textContent ?? "";
}

function selectRow(name: string) {
  const target = [...mounted!.container.querySelectorAll("tbody tr")].find((element) => element.textContent?.includes(name));
  if (!target) throw new Error(`row ${name} not found`);
  click(target);
}

describe("KubePanel", () => {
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

  it("watches only the visible list", async () => {
    mountPanel();
    await flushUntil(() => mocks.watch.mock.calls.length === 1);
    chooseSelectOption(mounted!.container, "Namespace", "kube-system");
    await flushUntil(() => mocks.watch.mock.calls.length === 2);
    expect(mocks.closeWatch).toHaveBeenCalledTimes(1);
    expect(mocks.list).toHaveBeenLastCalledWith("k-1", { group: "", version: "v1", resource: "pods" }, "kube-system");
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
    expect(mocks.delete).not.toHaveBeenCalled();
  });

  it("scales a deployment to the entered replica count", async () => {
    mocks.promptText.mockResolvedValue("3");
    mocks.scale.mockResolvedValue(undefined);
    mountPanel();
    await flushUntil(() => tableText().includes("web-1"));
    chooseSelectOption(mounted!.container, "Resource kind", "Deployment");
    await flushUntil(() => mocks.watch.mock.calls.length === 2 && tableText().includes("web-1"));
    expect(mocks.list).toHaveBeenLastCalledWith("k-1", { group: "apps", version: "v1", resource: "deployments" }, "apps");
    selectRow("web-1");
    await flushUntil(() => mounted!.container.textContent?.includes("kind: Pod") === true);
    clickButton(mounted!.container, "Scale");
    await flushUntil(() => mocks.scale.mock.calls.length === 1);
    expect(mocks.scale.mock.calls[0]).toEqual(["k-1", { group: "apps", version: "v1", resource: "deployments" }, "apps", "web-1", 3, undefined]);
    await flushUntil(() => mocks.toast.mock.calls.some(([kind]) => kind === "success"));
  });

  it("shows the connection error with a retry", async () => {
    mocks.info.mockRejectedValueOnce(new Error("The cluster refused the credential"));
    mountPanel();
    await flushUntil(() => mounted!.container.textContent?.includes("refused the credential") === true);
    expect(mocks.list).not.toHaveBeenCalled();
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => tableText().includes("web-1"));
  });
});
