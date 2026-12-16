import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { KUBE_FOCUS_EXPIRY_MS, clearKubeFocus, expireKubeFocus, requestKubeFocus, useKubeFocus } from "../../features/kube/kubeFocus";

const PODS = { group: "", version: "v1", resource: "pods" };

beforeEach(() => {
  vi.useFakeTimers();
  useKubeFocus.setState({ requests: {} });
});
afterEach(() => {
  vi.useRealTimers();
});

describe("kube focus requests", () => {
  it("drops a request no cluster tab took in time", () => {
    const nonce = requestKubeFocus("k-1", { resource: PODS, namespace: "apps", name: "web-1" });
    expireKubeFocus("k-1", nonce);
    vi.advanceTimersByTime(KUBE_FOCUS_EXPIRY_MS - 1);
    expect(useKubeFocus.getState().requests["k-1"]).toMatchObject({ name: "web-1" });
    vi.advanceTimersByTime(1);
    expect(useKubeFocus.getState().requests["k-1"]).toBeUndefined();
  });

  it("does not let an older request's expiry or clear drop a newer one", () => {
    const old = requestKubeFocus("k-1", { resource: PODS, namespace: "apps", name: "web-1" });
    expireKubeFocus("k-1", old);
    requestKubeFocus("k-1", { resource: PODS, namespace: "apps", name: "web-2" });
    requestKubeFocus("k-2", { resource: PODS, namespace: "", name: "other" });
    clearKubeFocus("k-1", old);
    vi.advanceTimersByTime(KUBE_FOCUS_EXPIRY_MS);
    expect(useKubeFocus.getState().requests["k-1"]).toMatchObject({ name: "web-2" });
    expect(useKubeFocus.getState().requests["k-2"]).toMatchObject({ name: "other" });
  });
});
