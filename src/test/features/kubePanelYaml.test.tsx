/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, flushUntil, mount, type MountedView } from "./reactTestUtils";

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
  replicas: vi.fn(),
  approveExecPlugin: vi.fn(),
  ask: vi.fn(),
  promptText: vi.fn(),
  toast: vi.fn(),
  closeWatch: vi.fn(),
  retryYaml: vi.fn(),
  web: false,
}));
vi.mock("../../ipc/env", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/env")>();
  return {
    ...actual,
    get WEB() {
      return mocks.web;
    },
  };
});
vi.mock("../../features/kube/KubePortForward", () => ({
  KubePortForward: (props: { kind: string; name: string }) => createElement("div", { "data-testid": "forward-dialog" }, `forward ${props.kind}/${props.name}`),
}));
const PRODUCTION_CHALLENGE = {
  kind: "kube_production_confirmation",
  targetSetHash: "a".repeat(64),
  commandHash: "b".repeat(64),
  requiredEnvironmentNames: ["production"],
  productionTargets: [{ sessionId: "k-1", sessionName: "prod", environment: "production", assetId: "k-1" }],
};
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
      replicas: mocks.replicas,
      approveExecPlugin: mocks.approveExecPlugin,
    },
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask, promptText: mocks.promptText };
});
vi.mock("../../features/kube/KubeYamlDialogs", () => ({
  KubeEditDialog: (props: { name: string; namespace: string; onClose: () => void; onProductionChallenge: (challenge: unknown, summary: string, retry: (names: string[]) => void) => void }) =>
    createElement("div", { "data-testid": "edit-dialog" }, `edit ${props.namespace}/${props.name}`,
      createElement("button", { type: "button", onClick: props.onClose }, "close-edit"),
      createElement("button", { type: "button", onClick: () => props.onProductionChallenge(PRODUCTION_CHALLENGE, "kubectl apply", mocks.retryYaml) }, "challenge-edit")),
  KubeCreateDialog: (props: { namespace: string; onClose: () => void }) =>
    createElement("div", { "data-testid": "create-dialog" }, `create in [${props.namespace}]`, createElement("button", { type: "button", onClick: props.onClose }, "close-create")),
}));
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

beforeEach(() => {
  vi.clearAllMocks();
  mocks.web = false;
  document.body.replaceChildren();
  mocks.info.mockResolvedValue({ server: "https://k:6443", version: "v1.31.0", defaultNamespace: "apps", resources: [DEPLOYMENTS, PODS], partialErrors: [] });
  mocks.namespaces.mockResolvedValue(["apps", "kube-system"]);
  mocks.list.mockResolvedValue({ columns: COLUMNS, rows: [row("web-1", "Running")], resourceVersion: "10", truncated: false });
  mocks.watch.mockResolvedValue({ streamId: "w1", close: mocks.closeWatch });
  mocks.access.mockResolvedValue({ delete: true, patch: true, scale: true, exec: true, logs: true, checked: true });
  mocks.get.mockResolvedValue("kind: Pod\n");
  mocks.events.mockResolvedValue([]);
  useUi.setState({ pushToast: mocks.toast });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(createElement(QueryClientProvider, { client }, createElement(KubePanel, { assetId: "k-1", visible: true })));
}

function text(): string {
  return document.body.textContent ?? "";
}

async function selectWeb() {
  await flushUntil(() => text().includes("web-1"));
  const target = [...mounted!.container.querySelectorAll("tbody tr")].find((element) => element.textContent?.includes("web-1"));
  click(target!);
}

describe("KubePanel YAML actions", () => {
  it("opens the editor for the selected object and the production confirmation it asks for", async () => {
    mountPanel();
    await selectWeb();
    await flushUntil(() => mocks.access.mock.calls.length > 0);
    clickButton(mounted!.container, "Edit");
    await flushUntil(() => text().includes("edit apps/web-1"));
    clickButton(document.body, "challenge-edit");
    await flushUntil(() => document.body.querySelector('[role="dialog"]') !== null);
    expect(text()).toContain("kubectl apply");
    clickButton(document.body, "close-edit");
    await flushUntil(() => !text().includes("edit apps/web-1"));
  });

  it("disables Edit when the cluster denies patch", async () => {
    mocks.access.mockResolvedValue({ delete: true, patch: false, scale: false, exec: true, logs: true, checked: true });
    mountPanel();
    await selectWeb();
    await flushUntil(() => {
      const edit = [...mounted!.container.querySelectorAll("button")].find((element) => element.textContent === "Edit");
      return edit?.disabled === true;
    });
    const edit = [...mounted!.container.querySelectorAll("button")].find((element) => element.textContent === "Edit")!;
    expect(edit.title).toBe("Your cluster permissions do not allow this");
  });

  it("creates from YAML in the selected namespace, or with no namespace for all namespaces", async () => {
    mountPanel();
    await flushUntil(() => text().includes("web-1"));
    clickButton(mounted!.container, "Create from YAML");
    await flushUntil(() => text().includes("create in [apps]"));
    clickButton(document.body, "close-create");
    chooseSelectOption(mounted!.container, "Namespace", "All namespaces");
    await flushUntil(() => mocks.watch.mock.calls.length === 2 && text().includes("web-1"));
    clickButton(mounted!.container, "Create from YAML");
    await flushUntil(() => text().includes("create in []"));
  });

  it("offers port forwarding on the desktop only", async () => {
    mocks.access.mockResolvedValue({ delete: true, patch: true, scale: true, exec: true, logs: true, portForward: true, checked: true });
    mountPanel();
    await selectWeb();
    await flushUntil(() => text().includes("Port forward"));
    clickButton(document.body, "Port forward");
    await flushUntil(() => text().includes("forward pod/web-1"));
    mounted?.unmount();
    mocks.web = true;
    mountPanel();
    await selectWeb();
    await flushUntil(() => text().includes("Edit"));
    expect(text()).not.toContain("Port forward");
  });
});
