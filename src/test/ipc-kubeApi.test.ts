import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  call: vi.fn(),
  createJsonChannel: vi.fn(),
  disposeChannel: vi.fn(),
}));
vi.mock("../ipc/commands", async () => {
  const { createFakeApi } = await import("./helpers/createFakeApi");
  return createFakeApi({ call: mocks.call });
});
vi.mock("../ipc/events", () => ({ createJsonChannel: mocks.createJsonChannel, disposeChannel: mocks.disposeChannel }));

import { KUBE_ASSET_KIND, decodeStreamData, kubeApi, type KubeStreamEvent } from "../ipc/kubeApi";

const pods = { group: "", version: "v1", resource: "pods" } as never;

// Each createJsonChannel call hands its event callback to the test and returns a distinct channel object.
let pushes: Array<(raw: Record<string, unknown>) => void>;
let channels: object[];

beforeEach(() => {
  vi.clearAllMocks();
  pushes = [];
  channels = [];
  mocks.call.mockResolvedValue({ streamId: "s-1" });
  mocks.createJsonChannel.mockImplementation((onEvent: (raw: Record<string, unknown>) => void) => {
    pushes.push(onEvent);
    const channel = { id: channels.length };
    channels.push(channel);
    return channel;
  });
});

describe("kubeApi unary wrappers", () => {
  it("sends each request as its typed kube command", async () => {
    await kubeApi.parseKubeconfig("cfg");
    await kubeApi.approveExecPlugin("aws", ["eks", "get-token"]);
    await kubeApi.approveExecPlugin("aws", ["eks"], ["AWS_PROFILE=prod"]);
    await kubeApi.info("a1");
    await kubeApi.info("a1", true);
    await kubeApi.namespaces("a1");
    await kubeApi.list("a1", pods, "apps");
    await kubeApi.get("a1", pods, "apps", "web");
    await kubeApi.events("a1", "apps", "uid-1");
    await kubeApi.access("a1", pods, "apps");
    await kubeApi.containers("a1", "apps", "web");
    await kubeApi.replicas("a1", pods, "apps", "web");
    expect(mocks.call.mock.calls).toEqual([
      ["kube_kubeconfig_parse", { kubeconfig: "cfg" }],
      ["kube_exec_plugin_approve", { command: "aws", args: ["eks", "get-token"], env: [] }],
      ["kube_exec_plugin_approve", { command: "aws", args: ["eks"], env: ["AWS_PROFILE=prod"] }],
      ["kube_info", { assetId: "a1", refresh: false }],
      ["kube_info", { assetId: "a1", refresh: true }],
      ["kube_namespaces", { assetId: "a1" }],
      ["kube_list", { assetId: "a1", resource: pods, namespace: "apps" }],
      ["kube_get", { assetId: "a1", resource: pods, namespace: "apps", name: "web" }],
      ["kube_events", { assetId: "a1", namespace: "apps", uid: "uid-1" }],
      ["kube_access", { assetId: "a1", resource: pods, namespace: "apps" }],
      ["kube_containers", { assetId: "a1", namespace: "apps", pod: "web" }],
      ["kube_replicas", { assetId: "a1", resource: pods, namespace: "apps", name: "web" }],
    ]);
  });

  it("passes the production confirmation through the mutating commands", async () => {
    const confirmation = { confirmed: true, targetSetHash: "h", commandHash: "c" };
    await kubeApi.delete("a1", pods, "apps", "web", confirmation);
    await kubeApi.scale("a1", pods, "apps", "web", 3, confirmation);
    await kubeApi.restart("a1", pods, "apps", "web");
    expect(mocks.call.mock.calls).toEqual([
      ["kube_delete", { assetId: "a1", resource: pods, namespace: "apps", name: "web", productionConfirmation: confirmation }],
      ["kube_scale", { assetId: "a1", resource: pods, namespace: "apps", name: "web", replicas: 3, productionConfirmation: confirmation }],
      ["kube_restart", { assetId: "a1", resource: pods, namespace: "apps", name: "web", productionConfirmation: undefined }],
    ]);
  });

  it("sends the overview, search and Helm commands", async () => {
    await kubeApi.overview();
    await kubeApi.overview(["a1"]);
    await kubeApi.search({ kind: "pods", name: "web" });
    await kubeApi.helmReleases("a1", "");
    await kubeApi.helmHistory("a1", "apps", "web");
    await kubeApi.helmRelease("a1", "apps", "web");
    await kubeApi.helmRelease("a1", "apps", "web", 3);
    await kubeApi.helmUninstallPlan("a1", "apps", "web");
    await kubeApi.helmUninstall("a1", "apps", "web", "d1", true, { confirmed: true });
    expect(mocks.call.mock.calls).toEqual([
      ["kube_overview", {}],
      ["kube_overview", { assetIds: ["a1"] }],
      ["kube_search", { kind: "pods", name: "web" }],
      ["kube_helm_releases", { assetId: "a1", namespace: "" }],
      ["kube_helm_history", { assetId: "a1", namespace: "apps", name: "web" }],
      ["kube_helm_release", { assetId: "a1", namespace: "apps", name: "web" }],
      ["kube_helm_release", { assetId: "a1", namespace: "apps", name: "web", revision: 3 }],
      ["kube_helm_uninstall_plan", { assetId: "a1", namespace: "apps", name: "web" }],
      ["kube_helm_uninstall", { assetId: "a1", namespace: "apps", name: "web", digest: "d1", confirmWide: true, productionConfirmation: { confirmed: true } }],
    ]);
  });

  it("sends exec input as base64 and resizes by stream id", async () => {
    await kubeApi.execInput("s-9", new TextEncoder().encode("ls\n"));
    await kubeApi.execResize("s-9", 120, 40);
    expect(mocks.call.mock.calls).toEqual([
      ["kube_exec_input", { streamId: "s-9", data: btoa("ls\n") }],
      ["kube_exec_resize", { streamId: "s-9", cols: 120, rows: 40 }],
    ]);
  });

  it("names the cluster asset kind", () => {
    expect(KUBE_ASSET_KIND).toBe("k8s");
  });
});

describe("kubeApi streams", () => {
  it("opens a watch on a fresh channel and forwards typed events only", async () => {
    const seen: KubeStreamEvent[] = [];
    const stream = await kubeApi.watch({ assetId: "a1", resource: pods, namespace: "apps", resourceVersion: "7" }, (e) => seen.push(e));
    expect(mocks.call).toHaveBeenCalledWith("kube_watch", { assetId: "a1", resource: pods, namespace: "apps", resourceVersion: "7", channel: channels[0] });
    expect(stream.streamId).toBe("s-1");
    pushes[0]!({ type: "ADDED", rows: [] });
    pushes[0]!({ nothing: true });
    pushes[0]!({ type: "RESYNC" });
    expect(seen).toEqual([{ type: "ADDED", rows: [] }, { type: "RESYNC" }]);
  });

  it("opens logs and exec with their request plus the channel", async () => {
    await kubeApi.logs({ assetId: "a1", namespace: "apps", pod: "web", tailLines: 100, follow: false }, () => undefined);
    await kubeApi.exec({ assetId: "a1", namespace: "apps", pod: "web", command: ["sh"], cols: 80, rows: 24 }, () => undefined);
    expect(mocks.call).toHaveBeenNthCalledWith(1, "kube_logs", { assetId: "a1", namespace: "apps", pod: "web", tailLines: 100, follow: false, channel: channels[0] });
    expect(mocks.call).toHaveBeenNthCalledWith(2, "kube_exec", { assetId: "a1", namespace: "apps", pod: "web", command: ["sh"], cols: 80, rows: 24, channel: channels[1] });
  });

  it("closes the stream once, releases the channel and drops later events", async () => {
    const seen: KubeStreamEvent[] = [];
    const stream = await kubeApi.logs({ assetId: "a1", namespace: "apps", pod: "web" }, (e) => seen.push(e));
    mocks.call.mockClear();
    stream.close();
    stream.close();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(mocks.call).toHaveBeenCalledWith("kube_stream_close", { streamId: "s-1" });
    expect(mocks.disposeChannel).toHaveBeenCalledTimes(1);
    expect(mocks.disposeChannel).toHaveBeenCalledWith(channels[0]);
    pushes[0]!({ type: "data", data: "aGk=" });
    expect(seen).toEqual([]);
  });

  it("ignores a failing stream close", async () => {
    const stream = await kubeApi.logs({ assetId: "a1", namespace: "apps", pod: "web" }, () => undefined);
    mocks.call.mockRejectedValueOnce(new Error("gone"));
    expect(() => stream.close()).not.toThrow();
    await Promise.resolve();
  });

  it("releases the channel and rethrows when the stream cannot start", async () => {
    const failure = new Error("denied");
    mocks.call.mockRejectedValueOnce(failure);
    await expect(kubeApi.exec({ assetId: "a1", namespace: "apps", pod: "web", command: ["sh"], cols: 1, rows: 1 }, () => undefined)).rejects.toBe(failure);
    expect(mocks.disposeChannel).toHaveBeenCalledWith(channels[0]);
    expect(mocks.call).toHaveBeenCalledTimes(1);
  });

  it("closes the server stream when the channel was closed before the start resolved", async () => {
    let finish!: (value: { streamId: string }) => void;
    mocks.call.mockImplementationOnce(() => new Promise((resolve) => (finish = resolve)));
    const opening = kubeApi.logs({ assetId: "a1", namespace: "apps", pod: "web" }, () => undefined);
    finish({ streamId: "late" });
    const stream = await opening;
    expect(stream.streamId).toBe("late");
    expect(mocks.call).toHaveBeenCalledTimes(1);
    stream.close();
    expect(mocks.call).toHaveBeenCalledWith("kube_stream_close", { streamId: "late" });
  });
});

describe("decodeStreamData", () => {
  it("decodes base64 payloads to bytes", () => {
    expect([...decodeStreamData({ type: "data", data: btoa("hi!") })]).toEqual([104, 105, 33]);
  });

  it("returns no bytes without data", () => {
    expect(decodeStreamData({ type: "data" })).toEqual(new Uint8Array());
  });
});
