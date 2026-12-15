/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { clickButton, deferred, flushUntil, mount, setInputValue, setSelectValue, click, type MountedView } from "./reactTestUtils";
import type { KubeStreamEvent } from "../../ipc/kubeApi";

const mocks = vi.hoisted(() => ({
  logs: vi.fn(),
  exec: vi.fn(),
  execInput: vi.fn(),
  execResize: vi.fn(),
  close: vi.fn(),
  terminal: null as null | {
    write: ReturnType<typeof vi.fn>;
    reset: ReturnType<typeof vi.fn>;
    focus: ReturnType<typeof vi.fn>;
    grid: { cols: number; rows: number };
  },
  onInput: null as ((data: string) => void) | null,
  resizeCallbacks: [] as Array<() => void>,
}));
vi.mock("../../ipc/kubeApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/kubeApi")>();
  return { ...actual, kubeApi: { logs: mocks.logs, exec: mocks.exec, execInput: mocks.execInput, execResize: mocks.execResize } };
});
vi.mock("../../features/kube/kubeModel", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../features/kube/kubeModel")>();
  return {
    ...actual,
    getKubeChallenge: (cause: { code?: string }) =>
      cause?.code === "needs_confirm" ? { kind: "kube_production_confirmation", targetSetHash: "t", commandHash: "c", requiredEnvironmentNames: [], productionTargets: [] } : null,
  };
});
vi.mock("../../features/sharing/PublicShareTerminal", () => ({
  PublicShareTerminal: (props: { onInput: (data: string) => void; onHandle: (handle: unknown) => void }) => {
    mocks.onInput = props.onInput;
    props.onHandle({
      write: mocks.terminal!.write,
      reset: mocks.terminal!.reset,
      focus: mocks.terminal!.focus,
      setHostSize: vi.fn(),
      localGrid: () => mocks.terminal!.grid,
    });
    return null;
  },
}));

import { KubeExec, KubeLogs } from "../../features/kube/KubeStreams";

type Listener = (event: KubeStreamEvent) => void;

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  mocks.resizeCallbacks = [];
  mocks.terminal = { write: vi.fn(), reset: vi.fn(), focus: vi.fn(), grid: { cols: 80, rows: 24 } };
  globalThis.ResizeObserver = class {
    constructor(callback: () => void) {
      mocks.resizeCallbacks.push(callback);
    }
    observe() {}
    disconnect() {}
    unobserve() {}
  } as unknown as typeof ResizeObserver;
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

const b64 = (text: string) => btoa(text);

describe("KubeLogs", () => {
  function mountLogs(containers = ["app", "sidecar"]) {
    mounted = mount(createElement(KubeLogs, { assetId: "k-1", namespace: "apps", pod: "web-1", containers }));
  }
  const logsText = () => mounted!.container.querySelector("[data-testid=kube-logs]")!.textContent;
  const select = (label: string) => mounted!.container.querySelector<HTMLSelectElement>(`select[aria-label="${label}"]`)!;

  function openLogs() {
    const listeners: Listener[] = [];
    mocks.logs.mockImplementation(async (_request: unknown, onEvent: Listener) => {
      listeners.push(onEvent);
      return { streamId: `l${listeners.length}`, close: mocks.close };
    });
    return listeners;
  }

  it("streams the first container with the default tail and follow", async () => {
    const listeners = openLogs();
    mountLogs();
    await flushUntil(() => listeners.length === 1);
    expect(mocks.logs.mock.calls[0]![0]).toEqual({ assetId: "k-1", namespace: "apps", pod: "web-1", container: "app", tailLines: 500, follow: true });
    act(() => listeners[0]!({ type: "data", data: b64("line one\n") }));
    act(() => listeners[0]!({ type: "data", data: b64("line two\n") }));
    expect(logsText()).toBe("line one\nline two\n");
  });

  it("restarts the stream when the container, tail or follow changes", async () => {
    const listeners = openLogs();
    mountLogs();
    await flushUntil(() => listeners.length === 1);
    act(() => listeners[0]!({ type: "data", data: b64("old") }));

    setSelectValue(select("Container"), "sidecar");
    await flushUntil(() => listeners.length === 2);
    expect(mocks.logs.mock.calls[1]![0]).toMatchObject({ container: "sidecar", tailLines: 500, follow: true });
    expect(mocks.close).toHaveBeenCalledTimes(1);
    expect(logsText()).toBe("");

    setSelectValue(select("Tail lines"), "2000");
    await flushUntil(() => listeners.length === 3);
    expect(mocks.logs.mock.calls[2]![0]).toMatchObject({ container: "sidecar", tailLines: 2000 });

    click(mounted!.container.querySelector<HTMLInputElement>("input[type=checkbox]")!);
    await flushUntil(() => listeners.length === 4);
    expect(mocks.logs.mock.calls[3]![0]).toMatchObject({ follow: false, tailLines: 2000 });
  });

  it("hides the container picker for a single container and omits an unknown container", async () => {
    const listeners = openLogs();
    mountLogs(["only"]);
    await flushUntil(() => listeners.length === 1);
    expect(select("Container")).toBeNull();
    expect(mocks.logs.mock.calls[0]![0]).toMatchObject({ container: "only" });
  });

  it("sends no container for a pod without containers", async () => {
    const listeners = openLogs();
    mountLogs([]);
    await flushUntil(() => listeners.length === 1);
    expect(mocks.logs.mock.calls[0]![0].container).toBeUndefined();
  });

  it("shows the end message, or a default when the log ends silently", async () => {
    const listeners = openLogs();
    mountLogs();
    await flushUntil(() => listeners.length === 1);
    act(() => listeners[0]!({ type: "end" }));
    expect(mounted!.container.textContent).toContain("The log ended");
    act(() => listeners[0]!({ type: "end", message: "pod deleted" }));
    expect(mounted!.container.textContent).toContain("pod deleted");
  });

  it("keeps only the newest two million characters", async () => {
    const listeners = openLogs();
    mountLogs();
    await flushUntil(() => listeners.length === 1);
    act(() => listeners[0]!({ type: "data", data: b64("a".repeat(1_500_000)) }));
    act(() => listeners[0]!({ type: "data", data: b64("b".repeat(1_000_000)) }));
    const text = logsText()!;
    expect(text.length).toBe(2_000_000);
    expect(text.endsWith("b".repeat(1_000_000))).toBe(true);
    expect(text.startsWith("a")).toBe(true);
  });

  it("reports a stream that fails to open", async () => {
    mocks.logs.mockRejectedValue(new Error("pods \"web-1\" not found"));
    mountLogs();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("not found"));
  });

  it("closes a stream that opens after unmount and ignores its events", async () => {
    const opened = deferred<{ streamId: string; close: () => void }>();
    mocks.logs.mockReturnValue(opened.promise);
    mountLogs();
    await flushUntil(() => mocks.logs.mock.calls.length === 1);
    mounted!.unmount();
    mounted = undefined;
    opened.resolve({ streamId: "late", close: mocks.close });
    await flushUntil(() => mocks.close.mock.calls.length === 1);
  });

  it("closes the open stream on unmount", async () => {
    const listeners = openLogs();
    mountLogs();
    await flushUntil(() => listeners.length === 1);
    await flushUntil(() => true);
    mounted!.unmount();
    mounted = undefined;
    expect(mocks.close).toHaveBeenCalledTimes(1);
  });

  it("follows a changed container list by switching to its first entry", async () => {
    const listeners = openLogs();
    mountLogs(["app", "sidecar"]);
    await flushUntil(() => listeners.length === 1);
    act(() => {
      mounted!.root.render(createElement(KubeLogs, { assetId: "k-1", namespace: "apps", pod: "web-2", containers: ["db"] }));
    });
    await flushUntil(() => mocks.logs.mock.calls.some((call) => call[0].container === "db"));
    expect(mocks.logs.mock.calls.at(-1)![0]).toMatchObject({ pod: "web-2", container: "db" });
  });
});

describe("KubeExec", () => {
  const onProductionChallenge = vi.fn();
  function mountExec(containers = ["app", "sidecar"]) {
    mounted = mount(createElement(KubeExec, { assetId: "k-1", namespace: "apps", pod: "web-1", containers, onProductionChallenge }));
  }
  const button = (name: string) => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === name);

  function openExec() {
    const listeners: Listener[] = [];
    mocks.exec.mockImplementation(async (_request: unknown, onEvent: Listener) => {
      listeners.push(onEvent);
      return { streamId: `x${listeners.length}`, close: mocks.close };
    });
    return listeners;
  }

  it("opens a shell with the typed command, container and terminal size", async () => {
    const listeners = openExec();
    mocks.terminal!.grid = { cols: 132, rows: 43 };
    mountExec();
    setInputValue(mounted!.container.querySelector<HTMLInputElement>("input[aria-label=Command]")!, "  /bin/bash   -l ");
    setSelectValue(mounted!.container.querySelector<HTMLSelectElement>("select[aria-label=Container]")!, "sidecar");
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => listeners.length === 1);
    expect(mocks.exec.mock.calls[0]![0]).toEqual({
      assetId: "k-1",
      namespace: "apps",
      pod: "web-1",
      container: "sidecar",
      command: ["/bin/bash", "-l"],
      cols: 132,
      rows: 43,
      productionConfirmation: undefined,
    });
    await flushUntil(() => mocks.terminal!.focus.mock.calls.length === 1);
    expect(mocks.terminal!.reset).toHaveBeenCalled();
    expect(button("Restart shell")).toBeDefined();
  });

  it("disables Open shell for an empty command", () => {
    mountExec();
    setInputValue(mounted!.container.querySelector<HTMLInputElement>("input[aria-label=Command]")!, "   ");
    expect(button("Open shell")!.disabled).toBe(true);
  });

  it("writes output to the terminal and reports the exit code", async () => {
    const listeners = openExec();
    mountExec(["app"]);
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => listeners.length === 1);
    act(() => listeners[0]!({ type: "data", data: b64("hello") }));
    expect(new TextDecoder().decode(mocks.terminal!.write.mock.calls[0]![0] as Uint8Array)).toBe("hello");
    act(() => listeners[0]!({ type: "end", code: 3 }));
    expect(mounted!.container.textContent).toContain("The command exited with code 3");
    expect(button("Open shell")).toBeDefined();
    act(() => listeners[0]!({ type: "end", message: "connection lost" }));
    expect(mounted!.container.textContent).toContain("connection lost");
  });

  it("forwards keystrokes to the stream and resizes when the grid changes", async () => {
    const listeners = openExec();
    mocks.execInput.mockResolvedValue(undefined);
    mocks.execResize.mockResolvedValue(undefined);
    mountExec(["app"]);
    mocks.onInput!("ignored before open");
    expect(mocks.execInput).not.toHaveBeenCalled();
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => listeners.length === 1);
    await flushUntil(() => mocks.terminal!.focus.mock.calls.length === 1);
    mocks.onInput!("ls\n");
    await flushUntil(() => mocks.execInput.mock.calls.length === 1);
    expect(mocks.execInput.mock.calls[0]![0]).toBe("x1");
    expect(new TextDecoder().decode(mocks.execInput.mock.calls[0]![1] as Uint8Array)).toBe("ls\n");

    mocks.terminal!.grid = { cols: 100, rows: 30 };
    const notify = () => mocks.resizeCallbacks.at(-1)!();
    notify();
    notify();
    expect(mocks.execResize).toHaveBeenCalledTimes(1);
    expect(mocks.execResize).toHaveBeenCalledWith("x1", 100, 30);
    mocks.terminal!.grid = { cols: 90, rows: 30 };
    notify();
    expect(mocks.execResize).toHaveBeenLastCalledWith("x1", 90, 30);
  });

  it("keeps working when sending input or a resize fails", async () => {
    const listeners = openExec();
    mocks.execInput.mockRejectedValue(new Error("closed"));
    mocks.execResize.mockRejectedValue(new Error("closed"));
    mountExec(["app"]);
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => listeners.length === 1);
    await flushUntil(() => mocks.terminal!.focus.mock.calls.length === 1);
    mocks.onInput!("a");
    await flushUntil(() => mocks.execInput.mock.calls.length === 1);
    mocks.onInput!("b");
    await flushUntil(() => mocks.execInput.mock.calls.length === 2);
    mocks.resizeCallbacks.at(-1)!();
    await flushUntil(() => mocks.execResize.mock.calls.length === 1);
  });

  it("closes the previous shell when it is restarted and ignores its late events", async () => {
    const listeners = openExec();
    mountExec(["app"]);
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => listeners.length === 1);
    await flushUntil(() => mocks.terminal!.focus.mock.calls.length === 1);
    clickButton(mounted!.container, "Restart shell");
    await flushUntil(() => listeners.length === 2);
    expect(mocks.close).toHaveBeenCalledTimes(1);
    act(() => listeners[0]!({ type: "end", code: 9 }));
    expect(mounted!.container.textContent).not.toContain("code 9");
  });

  it("shows a failure to open the shell", async () => {
    mocks.exec.mockRejectedValue(new Error("container not found"));
    mountExec(["app"]);
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("container not found"));
    expect(button("Open shell")).toBeDefined();
  });

  it("hands a production challenge to the caller and retries with the confirmation", async () => {
    mocks.exec.mockRejectedValueOnce({ code: "needs_confirm" });
    const listeners = openExec();
    mountExec(["app"]);
    clickButton(mounted!.container, "Open shell");
    await flushUntil(() => onProductionChallenge.mock.calls.length === 1);
    const retry = onProductionChallenge.mock.calls[0]![1] as (names: string[]) => void;
    act(() => retry(["prod"]));
    await flushUntil(() => listeners.length === 1);
    expect(mocks.exec.mock.calls[1]![0].productionConfirmation).toEqual({
      confirmed: true,
      targetSetHash: "t",
      commandHash: "c",
      environmentNames: ["prod"],
    });
  });
});
