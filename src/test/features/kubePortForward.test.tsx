/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { clickButton, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  createKube: vi.fn(),
  list: vi.fn(),
  retry: vi.fn(),
  remove: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
  close: vi.fn(),
  challenge: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, forwardApi: { createKube: mocks.createKube, list: mocks.list, retry: mocks.retry, remove: mocks.remove } };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});

import { KubePortForward } from "../../features/kube/KubePortForward";
import { firstPort, isExposureRisk, isKubeForward, kubeForwardEndpoint, kubeForwardTarget } from "../../features/kube/kubeForward";
import { useUi } from "../../app/store";
import { handleAndroidBack } from "../../app/androidBack";

function forward(id: string, assetId: string, status: "active" | "failed" = "active") {
  return {
    id,
    sessionId: "",
    hostId: assetId,
    status,
    listenHost: "127.0.0.1",
    listenPort: 18080,
    targetHost: "pod/web-1",
    targetPort: 80,
    kind: "kube",
    createdAt: 1,
    kube: { target: { assetId, namespace: "apps", kind: "pod", name: "web-1", port: 80 }, endpoint: { pod: "web-1", port: 80 } },
  };
}

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.list.mockResolvedValue([forward("f1", "k-1", "failed"), forward("f2", "other"), { ...forward("f3", "k-1"), kind: "local", kube: undefined }]);
  mocks.createKube.mockResolvedValue(forward("f4", "k-1"));
  mocks.retry.mockResolvedValue(forward("f1", "k-1"));
  mocks.remove.mockResolvedValue(undefined);
  useUi.setState({ pushToast: mocks.toast });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountDialog(kind: "pod" | "service" = "pod", defaultPort: number | null = 80) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(
    createElement(QueryClientProvider, { client }, createElement(KubePortForward, { assetId: "k-1", namespace: "apps", kind, name: "web-1", defaultPort, onClose: mocks.close, onProductionChallenge: mocks.challenge })),
  );
}

function input(id: string): HTMLInputElement {
  return document.getElementById(id) as HTMLInputElement;
}

function body(): string {
  return document.body.textContent ?? "";
}

describe("KubePortForward", () => {
  it("takes the focus and closes on Escape and Android back", () => {
    mountDialog();
    const dialog = document.body.querySelector('[role="dialog"]')!;
    expect(dialog.contains(document.activeElement)).toBe(true);
    act(() => {
      input("kube-forward-target").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(mocks.close).toHaveBeenCalledTimes(1);
    act(() => { expect(handleAndroidBack()).toBe(true); });
    expect(mocks.close).toHaveBeenCalledTimes(2);
  });

  it("starts a loopback forward on a free port and lists only this cluster's kube forwards", async () => {
    mountDialog();
    await flushUntil(() => body().includes("Failed"));
    expect(document.querySelectorAll('[data-testid="kube-forwards"] li')).toHaveLength(1);
    expect(input("kube-forward-target").value).toBe("80");
    expect(input("kube-forward-host").value).toBe("127.0.0.1");
    clickButton(document.body, "Start forward");
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.createKube).toHaveBeenCalledWith({ target: { assetId: "k-1", namespace: "apps", kind: "pod", name: "web-1", port: 80 }, listenHost: "127.0.0.1", listenPort: 0 });
    expect(mocks.toast).toHaveBeenCalledWith("success", "Forwarding 127.0.0.1:18080 to pod apps/web-1:80");
  });

  it("asks before listening on a non-loopback address", async () => {
    const risk = { code: "needs_confirm", message: "risk", detail: { risk: "unauthenticated_exposed_kube_forward", listenHost: "0.0.0.0" } };
    mocks.createKube.mockRejectedValueOnce(risk).mockResolvedValueOnce(forward("f5", "k-1"));
    mocks.ask.mockResolvedValueOnce(true);
    mountDialog("service", null);
    expect(body()).toContain("Service port");
    expect((document.querySelector(".nx-btn-primary") as HTMLButtonElement).disabled).toBe(true);
    setInputValue(input("kube-forward-target"), "8080");
    setInputValue(input("kube-forward-local"), "18080");
    setInputValue(input("kube-forward-host"), "0.0.0.0");
    clickButton(document.body, "Start forward");
    await flushUntil(() => mocks.createKube.mock.calls.length === 2);
    expect(mocks.createKube.mock.calls[1]![0]).toMatchObject({ listenHost: "0.0.0.0", listenPort: 18080, acknowledgeRisk: true, target: { kind: "service", port: 8080 } });
    expect(String(mocks.ask.mock.calls[0]![0])).toContain("0.0.0.0");
  });

  it("shows errors, declined risks and invalid ports", async () => {
    mocks.createKube.mockRejectedValueOnce({ code: "not_found", message: "The service web-1 has no ready pod" });
    mountDialog();
    clickButton(document.body, "Start forward");
    await flushUntil(() => body().includes("no ready pod"));
    mocks.createKube.mockRejectedValueOnce({ code: "needs_confirm", message: "risk", detail: { risk: "unauthenticated_exposed_kube_forward" } });
    mocks.ask.mockResolvedValueOnce(false);
    clickButton(document.body, "Start forward");
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    expect(mocks.createKube).toHaveBeenCalledTimes(2);
    setInputValue(input("kube-forward-local"), "70000");
    expect(body()).toContain("Ports are whole numbers up to 65535");
    mocks.ask.mockResolvedValueOnce(true);
    clickButton(document.body, "Close");
    await flushUntil(() => mocks.close.mock.calls.length === 1);
  });

  it("asks before typed values are lost, but not once a forward uses them", async () => {
    const escape = () => act(() => {
      input("kube-forward-target").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    mountDialog();
    setInputValue(input("kube-forward-local"), "18080");
    mocks.ask.mockResolvedValueOnce(false);
    escape();
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    expect(mocks.close).not.toHaveBeenCalled();
    let finish!: (spec: unknown) => void;
    mocks.createKube.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    clickButton(document.body, "Start forward");
    expect(body()).toContain("The forward is starting");
    await act(async () => finish(forward("f4", "k-1")));
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    // The values are in use now, so nothing is lost.
    escape();
    await flushUntil(() => mocks.close.mock.calls.length === 1);
    expect(mocks.ask).toHaveBeenCalledTimes(1);
  });

  it("closes while a forward starts and reports a failure afterwards", async () => {
    mountDialog();
    setInputValue(input("kube-forward-local"), "18080");
    let fail!: (cause: unknown) => void;
    mocks.createKube.mockReturnValueOnce(new Promise((_, reject) => { fail = reject; }));
    clickButton(document.body, "Start forward");
    act(() => {
      input("kube-forward-target").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(mocks.close).toHaveBeenCalledTimes(1);
    expect(mocks.ask).not.toHaveBeenCalled();
    mounted!.unmount();
    mounted = undefined;
    await act(async () => fail({ code: "not_found", message: "The service web-1 has no ready pod" }));
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringMatching(/^Starting the forward to pod\/web-1:80 failed: .*no ready pod/));
  });

  it("restarts and stops a listed forward", async () => {
    mountDialog();
    await flushUntil(() => body().includes("Failed"));
    clickButton(document.body, "Restart");
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.retry).toHaveBeenCalledWith("f1", undefined, undefined);
    mocks.remove.mockRejectedValueOnce({ code: "internal", message: "cannot close" });
    clickButton(document.body, "Stop");
    await flushUntil(() => mocks.toast.mock.calls.length === 2);
    expect(mocks.toast.mock.calls[1]![0]).toBe("error");
  });
});

const CHALLENGE = {
  code: "needs_confirm",
  message: "confirm",
  detail: {
    kind: "kube_production_confirmation",
    targetSetHash: "a".repeat(64),
    commandHash: "b".repeat(64),
    requiredEnvironmentNames: ["production"],
    productionTargets: [{ sessionId: "k-1", sessionName: "prod", environment: "production", assetId: "k-1" }],
  },
};
const CONFIRMATION = { confirmed: true, targetSetHash: "a".repeat(64), commandHash: "b".repeat(64), environmentNames: ["production"] };

describe("KubePortForward on a production cluster", () => {
  it("asks for the typed confirmation before starting and starts with it", async () => {
    mocks.createKube.mockRejectedValueOnce(CHALLENGE);
    mountDialog();
    clickButton(document.body, "Start forward");
    await flushUntil(() => mocks.challenge.mock.calls.length === 1);
    const [challenge, summary, retry] = mocks.challenge.mock.calls[0]! as [unknown, string, (names: string[]) => void];
    expect(challenge).toMatchObject({ commandHash: "b".repeat(64) });
    expect(summary).toBe("kubectl port-forward -n apps pod/web-1 :80");
    await act(async () => retry(["production"]));
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.createKube.mock.calls[1]![0]).toMatchObject({ confirmation: CONFIRMATION });
  });

  it("asks again before a restart", async () => {
    mocks.retry.mockRejectedValueOnce(CHALLENGE);
    mountDialog();
    await flushUntil(() => body().includes("Failed"));
    clickButton(document.body, "Restart");
    await flushUntil(() => mocks.challenge.mock.calls.length === 1);
    expect(mocks.toast).not.toHaveBeenCalled();
    const retry = mocks.challenge.mock.calls[0]![2] as (names: string[]) => void;
    await act(async () => retry(["production"]));
    await flushUntil(() => mocks.toast.mock.calls.length === 1);
    expect(mocks.retry).toHaveBeenLastCalledWith("f1", undefined, CONFIRMATION);
  });
});

describe("kubeForward", () => {
  it("labels kube forwards and reads ports", () => {
    const spec = forward("f1", "k-1");
    expect(isKubeForward(spec)).toBe(true);
    expect(isKubeForward({ ...spec, kind: "local" })).toBe(false);
    expect(kubeForwardTarget(spec)).toBe("pod apps/web-1:80");
    expect(kubeForwardTarget({ ...spec, kube: undefined })).toBe("pod/web-1:80");
    expect(kubeForwardEndpoint(spec)).toBe("pod web-1:80");
    expect(kubeForwardEndpoint({ ...spec, kube: undefined })).toBe("");
    const columns = [{ name: "Name", type: "string", priority: 0 }, { name: "Port(s)", type: "string", priority: 0 }];
    expect(firstPort(columns, ["web", "80/TCP,443/TCP"])).toBe(80);
    expect(firstPort(columns, ["web", "<none>"])).toBeNull();
    expect(firstPort(columns, ["web", "99999/TCP"])).toBeNull();
    expect(firstPort([columns[0]!], ["web"])).toBeNull();
    expect(isExposureRisk({ code: "needs_confirm", detail: { risk: "unauthenticated_exposed_kube_forward" } })).toBe(true);
    expect(isExposureRisk({ code: "needs_confirm", detail: { risk: "other" } })).toBe(false);
    expect(isExposureRisk(null)).toBe(false);
  });
});
