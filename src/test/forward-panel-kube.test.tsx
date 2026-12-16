/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, flushUntil, mount, setInputValue, type MountedView } from "./features/reactTestUtils";

const mocks = vi.hoisted(() => ({
  forwardEnv: vi.fn(),
  forwardList: vi.fn(),
  forwardRetry: vi.fn(),
  forwardRemove: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return { ...actual, forwardApi: { env: mocks.forwardEnv, list: mocks.forwardList, retry: mocks.forwardRetry, remove: mocks.forwardRemove } };
});
vi.mock("../ui/dialogs", () => ({ ask: mocks.ask }));

import { ForwardPanel } from "../features/forward/ForwardPanel";
import { useUi } from "../app/store";

const KUBE_FORWARD = {
  id: "k1",
  sessionId: "",
  hostId: "cluster-1",
  status: "failed" as const,
  error: "The port forward stopped: pods \"web-1\" not found",
  listenHost: "127.0.0.1",
  listenPort: 18080,
  targetHost: "service/web",
  targetPort: 8080,
  kind: "kube",
  createdAt: 1,
  kube: { target: { assetId: "cluster-1", namespace: "apps", kind: "service", name: "web", port: 8080 }, endpoint: { pod: "web-1", port: 8000 } },
};

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.forwardEnv.mockResolvedValue({ listenHost: "127.0.0.1" });
  mocks.forwardList.mockResolvedValue([KUBE_FORWARD]);
  mocks.forwardRetry.mockResolvedValue({ ...KUBE_FORWARD, status: "active" });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("ForwardPanel with Kubernetes forwards", () => {
  it("lists a kube forward with its target and pod and restarts it without a session", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(createElement(QueryClientProvider, { client }, createElement(ForwardPanel, {})));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("service apps/web:8080"));
    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("Kubernetes forwarding");
    expect(text).toContain("pod web-1:8000");
    expect(text).toContain("127.0.0.1:18080");
    expect(text).toContain("not found");
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.forwardRetry).toHaveBeenCalledWith("k1", undefined, undefined);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Forward restored");
    await flushUntil(() => mocks.forwardList.mock.calls.length >= 2);
  });

  it("reports a failed restart", async () => {
    mocks.forwardRetry.mockRejectedValue({ code: "not_found", message: "The service web has no ready pod" });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(createElement(QueryClientProvider, { client }, createElement(ForwardPanel, {})));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("service apps/web:8080"));
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.toast.mock.calls[0]![0]).toBe("error");
    expect(String(mocks.toast.mock.calls[0]![1])).toContain("no ready pod");
    await flushUntil(() => mocks.forwardList.mock.calls.length >= 2);
  });

  it("asks for the typed confirmation before restarting a forward to a production cluster", async () => {
    mocks.forwardRetry.mockRejectedValueOnce({
      code: "needs_confirm",
      message: "confirm",
      detail: {
        kind: "kube_production_confirmation",
        targetSetHash: "a".repeat(64),
        commandHash: "b".repeat(64),
        requiredEnvironmentNames: ["production"],
        productionTargets: [{ sessionId: "cluster-1", sessionName: "prod", environment: "production", assetId: "cluster-1" }],
      },
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(createElement(QueryClientProvider, { client }, createElement(ForwardPanel, {})));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("service apps/web:8080"));
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => document.body.textContent?.includes("kubectl port-forward -n apps service/web :8080") ?? false);
    expect(mocks.toast).not.toHaveBeenCalled();
    const input = document.querySelector<HTMLInputElement>('input[aria-label^="Enter the environment name"]')!;
    setInputValue(input, "production");
    clickButton(document.body, "Confirm run (1)");
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.forwardRetry).toHaveBeenLastCalledWith("k1", undefined, {
      confirmed: true,
      targetSetHash: "a".repeat(64),
      commandHash: "b".repeat(64),
      environmentNames: ["production"],
    });
    await flushUntil(() => mocks.forwardList.mock.calls.length >= 3);
  });
});
