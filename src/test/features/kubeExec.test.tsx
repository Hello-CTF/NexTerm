/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { clickButton, deferred, flushUntil, mount, type MountedView } from "./reactTestUtils";
import type { KubeStreamEvent } from "../../ipc/kubeApi";

const mocks = vi.hoisted(() => ({
  exec: vi.fn(),
  execInput: vi.fn(),
  execResize: vi.fn(),
  close: vi.fn(),
  onInput: null as ((data: string) => void) | null,
}));
vi.mock("../../ipc/kubeApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/kubeApi")>();
  return { ...actual, kubeApi: { exec: mocks.exec, execInput: mocks.execInput, execResize: mocks.execResize } };
});
vi.mock("../../features/sharing/PublicShareTerminal", () => ({
  PublicShareTerminal: (props: { onInput: (data: string) => void; onHandle: (handle: unknown) => void }) => {
    mocks.onInput = props.onInput;
    props.onHandle({ write: vi.fn(), reset: vi.fn(), focus: vi.fn(), setHostSize: vi.fn(), localGrid: () => ({ cols: 80, rows: 24 }) });
    return null;
  },
}));

import { KubeExec } from "../../features/kube/KubeStreams";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  globalThis.ResizeObserver ??= class {
    observe() {}
    disconnect() {}
    unobserve() {}
  } as unknown as typeof ResizeObserver;
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountExec() {
  mounted = mount(createElement(KubeExec, { assetId: "k-1", namespace: "apps", pod: "web-1", containers: ["app"], onProductionChallenge: vi.fn() }));
}

describe("KubeExec", () => {
  it("sends keystrokes one at a time in typing order", async () => {
    mocks.exec.mockImplementation(async (_request: unknown, _onEvent: (event: KubeStreamEvent) => void) => ({ streamId: "x1", close: mocks.close }));
    const first = deferred<void>();
    mocks.execInput.mockImplementationOnce(() => first.promise).mockResolvedValue(undefined);
    mountExec();
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => mocks.exec.mock.calls.length === 1);
    await flushUntil(() => true);
    mocks.onInput!("a");
    mocks.onInput!("b");
    await flushUntil(() => mocks.execInput.mock.calls.length >= 1);
    expect(mocks.execInput).toHaveBeenCalledTimes(1);
    first.resolve();
    await flushUntil(() => mocks.execInput.mock.calls.length === 2);
    expect(new TextDecoder().decode(mocks.execInput.mock.calls[0]![1] as Uint8Array)).toBe("a");
    expect(new TextDecoder().decode(mocks.execInput.mock.calls[1]![1] as Uint8Array)).toBe("b");
  });

  it("closes a shell that opens after the view is gone", async () => {
    const opened = deferred<{ streamId: string; close: () => void }>();
    mocks.exec.mockReturnValue(opened.promise);
    mountExec();
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => mocks.exec.mock.calls.length === 1);
    mounted!.unmount();
    mounted = undefined;
    opened.resolve({ streamId: "late", close: mocks.close });
    await flushUntil(() => mocks.close.mock.calls.length === 1);
  });
});
