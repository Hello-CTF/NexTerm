/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    create: vi.fn(),
    update: vi.fn(),
    groupList: vi.fn(),
    listAssets: vi.fn(),
    listCredentials: vi.fn(),
    setCredential: vi.fn(),
    parseKubeconfig: vi.fn(),
    toast: vi.fn(),
  };
});
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      create: mocks.create,
      update: mocks.update,
      groupList: mocks.groupList,
      groupCreate: vi.fn(),
      groupUpdate: vi.fn(),
      groupDelete: vi.fn(),
      list: mocks.listAssets,
      readKeyFile: vi.fn(),
      auditQuery: vi.fn(),
    },
    vaultApi: { listCredentials: mocks.listCredentials, setCredential: mocks.setCredential },
    sessionApi: { probe: vi.fn(), connect: vi.fn() },
    terminalApi: {},
  };
});
vi.mock("../../ipc/kubeApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/kubeApi")>();
  return { ...actual, kubeApi: { ...actual.kubeApi, parseKubeconfig: mocks.parseKubeconfig } };
});

import { AssetEditor } from "../../features/explorer/AssetTree";
import { useUi } from "../../app/store";
import type { Asset } from "../../ipc/commands";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.groupList.mockResolvedValue([]);
  mocks.listAssets.mockResolvedValue([]);
  mocks.listCredentials.mockResolvedValue([]);
  mocks.create.mockResolvedValue({ id: "saved" });
  mocks.update.mockResolvedValue({ id: "saved" });
  mocks.setCredential.mockResolvedValue({ id: "cred-new" });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountEditor(initial?: Asset) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(
    createElement(QueryClientProvider, { client }, createElement(AssetEditor, { kind: "asset", initial, onClose: vi.fn(), onSaved: vi.fn() })),
  );
}

function field(label: string): HTMLInputElement | HTMLTextAreaElement {
  const element = mounted!.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[aria-label="${label}"]`);
  if (!element) throw new Error(`no field ${label}`);
  return element;
}

async function save(): Promise<void> {
  const button = clickButton(mounted!.container, "Save");
  await flushUntil(() => button.textContent?.trim() === "Save" && !button.disabled);
}

describe("AssetEditor Kubernetes cluster", () => {
  it("stores the token in the vault and the TLS settings in the options", async () => {
    mountEditor();
    chooseSelectOption(mounted!.container, "Type", "Kubernetes cluster");
    await flush();
    setInputValue(mounted!.container.querySelector("input.nx-input") as HTMLInputElement, "prod");
    setInputValue(mounted!.container.querySelector('input[placeholder="1.2.3.4"]') as HTMLInputElement, "10.0.0.5");
    setInputValue(field("Kubernetes credential"), "  token-123  ");
    setInputValue(field("Default namespace"), "apps");
    setInputValue(field("CA certificate"), "-----BEGIN CERTIFICATE-----");
    await save();

    expect(mocks.setCredential).toHaveBeenCalledWith("prod", "kube_token", "token-123", {});
    expect(mocks.create).toHaveBeenCalledOnce();
    expect(mocks.create.mock.calls[0]![0]).toMatchObject({
      kind: "k8s",
      host: "10.0.0.5",
      port: 6443,
      authKind: "token",
      credId: "cred-new",
      options: { namespace: "apps", caData: "-----BEGIN CERTIFICATE-----" },
    });
    // AI reads stay off unless the cluster allows them.
    expect(mocks.create.mock.calls[0]![0].options).not.toHaveProperty("aiRead");
  });

  it("stores the permission for the AI assistant to read the cluster", async () => {
    mountEditor({ id: "k-1", kind: "k8s", name: "prod", host: "10.0.0.5", port: 6443, authKind: "token", credId: "cred-1", options: { namespace: "apps" } } as unknown as Asset);
    await flush();
    const allow = [...mounted!.container.querySelectorAll("label")].find((label) => label.textContent?.includes("Allow the AI assistant to read this cluster"))!.querySelector("input")!;
    expect(allow.checked).toBe(false);
    click(allow);
    await save();
    const saved = (mocks.update.mock.calls[0] ?? mocks.create.mock.calls[0])!;
    expect(JSON.stringify(saved)).toContain('"aiRead":true');
  });

  it("refuses to save a new cluster without a credential", async () => {
    mountEditor();
    chooseSelectOption(mounted!.container, "Type", "Kubernetes cluster");
    await flush();
    setInputValue(mounted!.container.querySelector("input.nx-input") as HTMLInputElement, "prod");
    setInputValue(mounted!.container.querySelector('input[placeholder="1.2.3.4"]') as HTMLInputElement, "10.0.0.5");
    await save();
    expect(mocks.create).not.toHaveBeenCalled();
    expect(mounted!.container.textContent).toContain("Add a bearer token, client certificate or kubeconfig");
  });

  it("keeps the stored credential when the field stays empty", async () => {
    mountEditor({
      id: "k-1", groupId: null, kind: "k8s", name: "prod", host: "10.0.0.5", port: 6443, username: null, authKind: "cert", keyPath: null,
      credId: "cred-old", options: { namespace: "apps", futureOption: 1 }, tags: "", note: "", sort: 0, createdAt: 0, updatedAt: 0, deletedAt: null, builtin: false,
    });
    await flush();
    await save();
    expect(mocks.setCredential).not.toHaveBeenCalled();
    expect(mocks.update.mock.calls[0]![0]).toMatchObject({ id: "k-1", authKind: "cert", credId: "cred-old", options: { namespace: "apps", futureOption: 1 } });
  });

  it("asks for a new credential when the authentication method changes", async () => {
    mountEditor({
      id: "k-1", groupId: null, kind: "k8s", name: "prod", host: "10.0.0.5", port: 6443, username: null, authKind: "cert", keyPath: null,
      credId: "cred-old", options: {}, tags: "", note: "", sort: 0, createdAt: 0, updatedAt: 0, deletedAt: null, builtin: false,
    });
    await flush();
    chooseSelectOption(mounted!.container, "Authentication", "Bearer token");
    await save();
    expect(mocks.update).not.toHaveBeenCalled();
    setInputValue(field("Kubernetes credential"), "token-2");
    await save();
    expect(mocks.setCredential).toHaveBeenCalledWith("prod", "kube_token", "token-2", {});
    expect(mocks.update.mock.calls[0]![0]).toMatchObject({ authKind: "token", credId: "cred-new" });
  });

  it("never carries an SSH credential over to a cluster and replaces a cluster credential in place", async () => {
    mountEditor({
      id: "s-1", groupId: null, kind: "ssh", name: "box", host: "10.0.0.5", port: 22, username: "root", authKind: "password", keyPath: null,
      credId: "ssh-pass", options: {}, tags: "", note: "", sort: 0, createdAt: 0, updatedAt: 0, deletedAt: null, builtin: false,
    });
    await flush();
    chooseSelectOption(mounted!.container, "Type", "Kubernetes cluster");
    await flush();
    await save();
    expect(mocks.update).not.toHaveBeenCalled();
    setInputValue(field("Kubernetes credential"), "token-1");
    await save();
    // A new credential, not an update of the SSH password.
    expect(mocks.setCredential).toHaveBeenCalledWith("box", "kube_token", "token-1", {});
    expect(mocks.update.mock.calls[0]![0]).toMatchObject({ kind: "k8s", authKind: "token", credId: "cred-new" });
  });

  it("replaces the stored secret of the same method instead of adding another", async () => {
    mountEditor({
      id: "k-1", groupId: null, kind: "k8s", name: "prod", host: "10.0.0.5", port: 6443, username: null, authKind: "token", keyPath: null,
      credId: "cred-old", options: {}, tags: "", note: "", sort: 0, createdAt: 0, updatedAt: 0, deletedAt: null, builtin: false,
    });
    mocks.setCredential.mockResolvedValue({ id: "cred-old" });
    await flush();
    setInputValue(field("Kubernetes credential"), "token-rotated");
    await save();
    expect(mocks.setCredential).toHaveBeenCalledWith("prod", "kube_token", "token-rotated", { id: "cred-old" });
    expect(mocks.update.mock.calls[0]![0]).toMatchObject({ credId: "cred-old" });
  });

  it("shows the program an exec plugin context runs before importing it", async () => {
    mocks.parseKubeconfig.mockResolvedValue([
      { name: "eks", current: true, cluster: "c", user: "u", host: "api.example", port: 443, authKind: "kubeconfig", secret: "doc", execPlugin: { command: "aws", args: ["eks", "get-token"], env: ["AWS_PROFILE=prod"], hash: "h" } },
    ]);
    mountEditor();
    chooseSelectOption(mounted!.container, "Type", "Kubernetes cluster");
    await flush();
    clickButton(mounted!.container, "Import from kubeconfig");
    await flush();
    setInputValue(field("Kubeconfig"), "apiVersion: v1");
    clickButton(mounted!.container, "Read contexts");
    await flushUntil(() => mounted!.container.querySelector('[data-testid="kube-exec-plugin-command"]') !== null);
    expect(mounted!.container.querySelector('[data-testid="kube-exec-plugin-command"] pre')?.textContent).toBe("aws eks get-token\nAWS_PROFILE=prod");
  });

  it("imports a kubeconfig context into the form", async () => {
    mocks.parseKubeconfig.mockResolvedValue([
      { name: "exec-ctx", current: false, cluster: "c", user: "u", host: "", port: 0, error: "This context uses an exec plugin" },
      { name: "prod-ctx", current: true, cluster: "c", user: "u", namespace: "web", host: "api.example", port: 443, apiPath: "/k8s/c-1", caData: "CA", authKind: "token", secret: "abc" },
    ]);
    mountEditor();
    chooseSelectOption(mounted!.container, "Type", "Kubernetes cluster");
    await flush();
    clickButton(mounted!.container, "Import from kubeconfig");
    await flush();
    setInputValue(field("Kubeconfig"), "apiVersion: v1");
    clickButton(mounted!.container, "Read contexts");
    await flushUntil(() => mounted!.container.textContent?.includes("Use this context") === true);
    expect(mocks.parseKubeconfig).toHaveBeenCalledWith("apiVersion: v1");
    clickButton(mounted!.container, "Use this context");
    await flush();
    expect((field("Default namespace") as HTMLInputElement).value).toBe("web");
    await save();
    expect(mocks.setCredential).toHaveBeenCalledWith("prod-ctx", "kube_token", "abc", {});
    expect(mocks.create.mock.calls[0]![0]).toMatchObject({
      kind: "k8s", name: "prod-ctx", host: "api.example", port: 443, authKind: "token",
      options: { namespace: "web", apiPath: "/k8s/c-1", caData: "CA" },
    });
  });
});

describe("kubeconfig in the phone apps", () => {
  const stored = {
    id: "k1", groupId: null, kind: "k8s", name: "cluster", host: "10.0.0.1", port: 6443, username: null, authKind: "kubeconfig", keyPath: null,
    credId: "cred", options: { context: "ctx" }, tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 1, deletedAt: null, builtin: false,
  } as unknown as Asset;

  it("offers a kubeconfig and says that programs cannot run", async () => {
    const userAgent = vi.spyOn(navigator, "userAgent", "get").mockReturnValue("Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X)");
    try {
      mountEditor(stored);
      await flush();
      expect(mounted!.container.textContent).toContain("Phones and tablets cannot run exec plugins");
      expect(mounted!.container.textContent).not.toContain("not in the browser");
      expect(field("Context").value).toBe("ctx");
    } finally {
      userAgent.mockRestore();
    }
  });
});
