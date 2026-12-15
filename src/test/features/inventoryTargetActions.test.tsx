/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement, StrictMode } from "react";
import { chooseSelectOption, click, clickButton, flush, flushUntil, mount, setInputValue, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  call: vi.fn(),
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, call: mocks.call };
});

import { InventoryTargetActions, ResetLiveOperationRegistry, SetCancelTimeoutForTest } from "../../features/explorer/InventoryTargetActions";

const dockerTarget = { type: "context", name: "prod", dockerEndpoint: "ssh://ops@prod.example" };
const podTarget = {
  type: "pod",
  context: "staging",
  namespace: "ops",
  pod: "api-0",
  container: "app",
  containers: ["app", "sidecar"],
};

let mounted: MountedView | undefined;

function render(props: Partial<Parameters<typeof InventoryTargetActions>[0]> & { kind: string; target: Record<string, unknown> }): MountedView {
  return mount(
    createElement(InventoryTargetActions, {
      ownerKey: "owner-a",
      ...props,
    }),
  );
}

function challengeFor(sessionName: string) {
  return {
    code: "needs_confirm",
    detail: {
      kind: "docker_production_confirmation",
      targetSetHash: "a".repeat(64),
      commandHash: "b".repeat(64),
      requiredEnvironmentNames: ["production"],
      productionTargets: [{ sessionId: "s1", sessionName, environment: "production" }],
    },
  };
}

function challenge() {
  return challengeFor("production");
}

function challengeWithoutNames() {
  const { requiredEnvironmentNames: _missing, ...detail } = challenge().detail;
  return { code: "needs_confirm", detail };
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  ResetLiveOperationRegistry();
  SetCancelTimeoutForTest(10000);
  mounted = undefined;
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("inventory target actions", () => {
  it("executes a docker context target with the typed exec request", async () => {
    mocks.call.mockResolvedValue({ output: "Linux\n", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    expect(m.container.textContent).toContain("context/prod");

    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "uname -a");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    expect(mocks.call).toHaveBeenCalledTimes(1);
    const [cmd, args] = mocks.call.mock.calls[0];
    expect(cmd).toBe("inventory_target_exec");
    expect(args.args).toMatchObject({
      kind: "docker-context",
      target: dockerTarget,
      action: "exec",
      container: "web",
      command: ["uname", "-a"],
      sessionId: undefined,
      confirmation: undefined,
    });
    expect(typeof args.args.operationId).toBe("string");
    expect(args.args.operationId.length).toBeGreaterThan(0);
    await waitForRendered(() => expect(m.container.textContent).toContain("Linux"));
    expect(m.container.textContent).toContain("Exit code 0");
  });

  it("requires a container for docker context targets", async () => {
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).not.toHaveBeenCalled();
    expect(m.container.textContent).toContain("Enter a container name");
  });

  it.each<[string, string[]]>([
    ["printf '%s\\n' 'hello world'", ["printf", "%s\\n", "hello world"]],
    ['sh -c "echo hello"', ["sh", "-c", "echo hello"]],
    ["printf a\\ b '' pre\"two words\"", ["printf", "a b", "", "pretwo words"]],
    ['printf "%s\\n" "$HOME"', ["printf", "%s\\n", "$HOME"]],
  ])("preserves quoted command arguments: %s", async (command, expected) => {
    mocks.call.mockResolvedValue({ output: "ok", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, command);
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call.mock.calls[0][1].args.command).toEqual(expected);
  });

  it.each(["echo 'unfinished", "echo unfinished\\"])("rejects incomplete command quoting: %s", async (command) => {
    const m = (mounted = render({ kind: "kubernetes", target: podTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, command);
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).not.toHaveBeenCalled();
    expect(m.container.textContent).toMatch(/Unclosed quote in the command|Incomplete escape character at the end of the command/);
  });

  it("selects the container for a kubernetes pod target", async () => {
    mocks.call.mockResolvedValue({ output: "ok\n", exitCode: 0 });
    const m = (mounted = render({ kind: "kubernetes", target: podTarget }));
    expect(m.container.textContent).toContain("ops/api-0");
    const select = m.container.querySelector<HTMLButtonElement>('button[aria-label="Containers"]')!;
    click(select);
    expect([...m.container.querySelectorAll('[role="listbox"] [role="option"]')].map((option) => option.textContent)).toEqual(["app", "sidecar"]);
    click(select);

    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    chooseSelectOption(m.container, "Containers", "sidecar");
    clickButton(m.container, "Run");
    await flush();

    expect(mocks.call).toHaveBeenCalledTimes(1);
    const [, args] = mocks.call.mock.calls[0];
    expect(args.args).toMatchObject({
      kind: "kubernetes",
      target: podTarget,
      action: "exec",
      container: "sidecar",
      command: ["true"],
    });
  });

  it("requires a managed session for server docker exec", async () => {
    const m = (mounted = render({
      kind: "docker-context",
      target: dockerTarget,
      requireSession: true,
      sessions: [{ id: "sess-1", name: "prod-host" }],
    }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).not.toHaveBeenCalled();
    expect(m.container.textContent).toContain("Choose a managed session");

    mocks.call.mockResolvedValue({ output: "ok\n", exitCode: 0 });
    chooseSelectOption(m.container, "Managed session", "prod-host");
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(mocks.call.mock.calls[0][1].args.sessionId).toBe("sess-1");
  });

  it("rejects a production challenge without environment names and does not retry", async () => {
    mocks.call.mockRejectedValueOnce(challengeWithoutNames());
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "uname -a");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    expect(document.body.querySelector('input[aria-label^="Enter the environment name"]')).toBeNull();
    expect(document.body.querySelector('input[aria-label="Enter the environment name production"]')).toBeNull();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(m.container.textContent).not.toContain("Exit code 0");
  });

  it("retries the M15 typed challenge with the typed environment names and a fresh operationId", async () => {
    mocks.call.mockRejectedValueOnce({
      code: "needs_confirm",
      detail: {
        kind: "docker_production_confirmation",
        targetSetHash: "a".repeat(64),
        commandHash: "b".repeat(64),
        requiredEnvironmentNames: ["production"],
        productionTargets: [{ sessionId: "s1", sessionName: "production", environment: "production" }],
      },
    }).mockResolvedValueOnce({ output: "ok\n", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "uname -a");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    const input = document.body.querySelector<HTMLInputElement>('input[aria-label="Enter the environment name production"]');
    if (!input) throw new Error("typed environment input not found");
    const confirm = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find(
      (button) => button.textContent?.includes("Confirm Run"),
    );
    expect(confirm?.disabled).toBe(true);
    setInputValue(input, "production");
    expect(confirm?.disabled).toBe(false);
    act(() => confirm!.click());
    await flush();

    expect(mocks.call).toHaveBeenCalledTimes(2);
    const retry = mocks.call.mock.calls[1][1].args;
    expect(retry.confirmation).toEqual({
      confirmed: true,
      targetSetHash: "a".repeat(64),
      commandHash: "b".repeat(64),
      environmentNames: ["production"],
    });
    expect(retry.command).toEqual(["uname", "-a"]);
    expect(retry.container).toBe("web");
    expect(retry.operationId).not.toBe(mocks.call.mock.calls[0][1].args.operationId);
    await waitForRendered(() => expect(m.container.textContent).toContain("ok"));
  });

  it("cancels the production confirmation without retrying", async () => {
    mocks.call.mockRejectedValueOnce(challenge());
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(document.body.querySelector('input[aria-label="Enter the environment name production"]')).not.toBeNull();

    const cancel = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("Cancel"));
    act(() => cancel!.click());
    await flush();
    expect(document.body.querySelector('input[aria-label="Enter the environment name production"]')).toBeNull();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(m.container.textContent).not.toContain("Exit code");
  });

  it("shows quoted arguments in production confirmation and retries the frozen argv", async () => {
    mocks.call.mockRejectedValueOnce(challenge()).mockResolvedValueOnce({ output: "ok", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, `printf '%s\\n' "it's fine"`);
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(document.body.textContent).toContain("'it'\\''s fine'");
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "changed");
    setInputValue(document.body.querySelector('input[aria-label="Enter the environment name production"]')!, "production");
    const confirm = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("Confirm Run"));
    act(() => confirm!.click());
    await flush();
    expect(mocks.call.mock.calls[1][1].args.command).toEqual(["printf", "%s\\n", "it's fine"]);
  });

  it("presents a non-zero exit code with the preserved output", async () => {
    mocks.call.mockRejectedValue({ code: "io", message: "The command ran but returned a non-zero exit code", detail: { exitCode: 7, output: "boom\n" } });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "false");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    const alert = m.container.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain("non-zero exit code");
    expect(alert?.textContent).toContain("Exit code 7");
    expect(alert?.textContent).toContain("boom");
  });

  it("clears the result with the settled clear action", async () => {
    mocks.call.mockResolvedValue({ output: "ok\n", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    await waitForRendered(() => expect(m.container.textContent).toContain("ok"));

    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.querySelector('[role="status"]')).toBeNull();
    expect(m.container.textContent).not.toContain("ok");
  });

  it("ignores an in-flight result and keeps the command visible as still running", async () => {
    let resolveExec: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveExec = resolve; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(m.container.textContent).toContain("Running…");

    clickButton(m.container, "Ignore result");
    await flush();
    const note = m.container.querySelector('[role="note"]');
    expect(note?.textContent).toContain("The command is still running on the target");
    expect(note?.textContent).toContain("does not mean the command has stopped");
    expect(m.container.textContent).not.toContain("Running…");

    await act(async () => { resolveExec({ output: "ignored secret\n", exitCode: 0 }); });
    await flush();
    expect(m.container.textContent).not.toContain("ignored secret");
    expect(m.container.querySelector('[role="status"]')).toBeNull();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Command finished");

    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.querySelector('[role="note"]')).toBeNull();
  });

  it("blocks re-execution while an ignored command is still running and keeps its notice", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    clickButton(m.container, "Ignore result");
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("The command is still running on the target");

    // B must not start while A is still running: no second call, the
    // execute action stays disabled, and A's notice is not dropped.
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("The command is still running on the target");

    // A settles: the notice updates and its output stays hidden, but the
    // ignored generation is still tracked until the notice is cleared.
    await act(async () => { resolveA({ output: "A secret\n", exitCode: 0 }); });
    await flush();
    expect(m.container.textContent).not.toContain("A secret");
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Command finished");
    expect(execButton()?.disabled).toBe(true);

    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.querySelector('[role="note"]')).toBeNull();
    expect(execButton()?.disabled).toBe(false);

    mocks.call.mockResolvedValueOnce({ output: "B ok\n", exitCode: 0 });
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    await waitForRendered(() => expect(m.container.textContent).toContain("B ok"));
  });

  it("keeps the running notice clear-proof and re-entry blocked until the ignored command settles", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    clickButton(m.container, "Ignore result");
    await flush();
    const note = () => m.container.querySelector('[role="note"]');
    expect(note()?.textContent).toContain("The command is still running on the target");

    // While A runs there is no effective clear: the button is absent, the
    // notice cannot be deleted, and B cannot start.
    const clearButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Clear");
    expect(clearButton()).toBeUndefined();
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(note()?.textContent).toContain("The command is still running on the target");

    // A settles: done is shown without output, only now may the notice be
    // cleared, and only clearing it re-enables execution.
    await act(async () => { resolveA({ output: "A secret\n", exitCode: 0 }); });
    await flush();
    expect(m.container.textContent).not.toContain("A secret");
    expect(note()?.textContent).toContain("Command finished");
    expect(execButton()?.disabled).toBe(true);
    expect(clearButton()).not.toBeUndefined();

    clickButton(m.container, "Clear");
    await flush();
    expect(note()).toBeNull();
    expect(execButton()?.disabled).toBe(false);
  });

  it("cancels an in-flight command and allows retry once the cancelled contract settles", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(m.container.textContent).toContain("Running…");

    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    const cancelArgs = mocks.call.mock.calls[1][1].args;
    expect(cancelArgs.action).toBe("cancel");
    expect(cancelArgs.kind).toBe("docker-context");
    expect(cancelArgs.target).toEqual(dockerTarget);
    expect(cancelArgs.container).toBe("web");
    // The cancel carries the frozen launch identity of the in-flight exec.
    expect(cancelArgs.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);
    expect(typeof cancelArgs.operationId).toBe("string");

    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    const note = m.container.querySelector('[role="note"]');
    expect(note?.textContent).toContain("Run canceled");
    expect(m.container.textContent).not.toContain("The command is still running on the target");
    expect(m.container.querySelector('[role="alert"]')).toBeNull();

    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(false);

    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.querySelector('[role="note"]')).toBeNull();
  });

  it("cancel after editing the container input still cancels the original exec", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "other");
    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    const cancelArgs = mocks.call.mock.calls[1][1].args;
    // The cancel reads the frozen launch snapshot, not the edited input.
    expect(cancelArgs.container).toBe("web");
    expect(cancelArgs.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);

    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
  });

  it("cancel after editing the session selection still cancels the original exec", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m = (mounted = render({
      kind: "docker-context",
      target: dockerTarget,
      requireSession: true,
      sessions: [{ id: "sess-1", name: "prod-host" }, { id: "sess-2", name: "other-host" }],
    }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    chooseSelectOption(m.container, "Managed session", "prod-host");
    clickButton(m.container, "Run");
    await flush();

    chooseSelectOption(m.container, "Managed session", "other-host");
    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    const cancelArgs = mocks.call.mock.calls[1][1].args;
    expect(cancelArgs.sessionId).toBe("sess-1");
    expect(cancelArgs.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);

    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
  });

  it("keeps the in-flight exec cancellable on target switch with the frozen snapshot", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(m.container.textContent).toContain("Running…");

    // Switch target while A is in flight: the operation is retained with
    // its cancel control (same owner), and B cannot start until it settles.
    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" })));
    await flush();
    expect(m.container.textContent).toContain("context/other");
    expect(m.container.textContent).toContain("Running…");
    expect(mocks.call).toHaveBeenCalledTimes(1);
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);

    // The retained operation is cancelled with its frozen snapshot; A
    // settles as cancelled and B is not polluted by A's late result.
    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    const cancelArgs = mocks.call.mock.calls[1][1].args;
    expect(cancelArgs.action).toBe("cancel");
    expect(cancelArgs.target).toEqual(dockerTarget);
    expect(cancelArgs.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);
    await act(async () => { rejectA({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.querySelector('[role="status"]')).toBeNull();
    expect(m.container.textContent).not.toContain("Run canceled");
    expect(execButton()?.disabled).toBe(false);
  });

  it("cancel after editing the command input still uses the original request", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "false");
    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    const cancelArgs = mocks.call.mock.calls[1][1].args;
    // The cancel reads the frozen launch snapshot, not the edited command.
    expect(cancelArgs.command).toEqual(["true"]);
    expect(cancelArgs.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);

    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
  });

  it("keeps the in-flight exec tracked on owner switch and restores cancel for the original owner", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    const operationIdA = mocks.call.mock.calls[0][1].args.operationId;

    // Switch to owner B: A's operation stays tracked with the switch-back
    // note and B cannot cancel it or start a replacement.
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await flush();
    expect(m.container.textContent).toContain("switch back to the account that started it to cancel");
    expect(mocks.call).toHaveBeenCalledTimes(1);
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);

    // Switch back to owner A: cancel is restored with A's own snapshot
    // identity and the operation is cancelled.
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" })));
    await flush();
    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    const cancelArgs = mocks.call.mock.calls[1][1].args;
    expect(cancelArgs.action).toBe("cancel");
    expect(cancelArgs.operationId).toBe(operationIdA);
    expect(cancelArgs.target).toEqual(dockerTarget);
    await act(async () => { rejectA({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(execButton()?.disabled).toBe(false);

    // B's own launch uses a fresh operationId, never A's.
    mocks.call.mockResolvedValueOnce({ output: "B ok\n", exitCode: 0 });
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(3);
    expect(mocks.call.mock.calls[2][1].args.operationId).not.toBe(operationIdA);
  });

  it("keeps cancel and ignore-results as distinct actions", async () => {
    let settleA: (resolve: boolean) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve, reject) => { settleA = (ok) => (ok ? resolve({ output: "A\n", exitCode: 0 }) : reject({ code: "io", message: "Run canceled", detail: { cancelled: true } })); }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    const cancelButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Cancel run");
    const ignoreButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Ignore result");
    expect(cancelButton()).not.toBeUndefined();
    expect(ignoreButton()).not.toBeUndefined();

    // Ignore never calls the cancel API and starts the still-running track.
    clickButton(m.container, "Ignore result");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("The command is still running on the target");

    // Settle A as ignored; the notice clears only through the clear action.
    await act(async () => { settleA(true); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Command finished");
    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.querySelector('[role="note"]')).toBeNull();

    // Cancel calls the cancel action and never opens the still-running track.
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { settleA = () => reject({ code: "io", message: "Run canceled", detail: { cancelled: true } }); }));
    clickButton(m.container, "Run");
    await flush();
    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(3);
    expect(mocks.call.mock.calls[2][1].args.action).toBe("cancel");
    await act(async () => { settleA(false); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
  });

  it("cancel transport failure surfaces the error and offers retry", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    // The cancel IPC fails: the error is visible and retryable, and the
    // operation is not silently dropped.
    mocks.call.mockRejectedValueOnce(new Error("transport down"));
    clickButton(m.container, "Cancel run");
    await flush();
    expect(m.container.textContent).toContain("Cancel failed:");
    expect(m.container.textContent).toContain("transport down");
    const retryButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Retry cancel");
    expect(retryButton()).not.toBeUndefined();
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);

    // Retry succeeds; the original exec settles as cancelled.
    mocks.call.mockResolvedValueOnce({});
    clickButton(m.container, "Retry cancel");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(3);
    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
    expect(execButton()?.disabled).toBe(false);
  });

  it("cancel pending retains the snapshot and blocks replacement until settle", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    let resolveCancel: (value: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    // The cancel IPC is slow: the pending state is visible, the snapshot
    // and cancel control are retained, and no replacement is allowed.
    mocks.call.mockImplementationOnce(() => new Promise((resolve) => { resolveCancel = resolve; }));
    clickButton(m.container, "Cancel run");
    await flush();
    expect(m.container.textContent).toContain("Canceling…");
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);

    // The cancel resolves; the original exec settles as cancelled.
    await act(async () => { resolveCancel({}); });
    await flush();
    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
    expect(execButton()?.disabled).toBe(false);
  });

  it("ignore then target switch keeps the operation cancellable and B isolated", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    clickButton(m.container, "Ignore result");
    await flush();
    expect(m.container.textContent).toContain("The command is still running on the target");

    // Switch target: the ignored operation stays live and cancellable with
    // its frozen snapshot; the new target cannot start a replacement.
    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" })));
    await flush();
    expect(m.container.textContent).toContain("The command is still running on the target");
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);

    // The ignored operation is cancelled with its frozen snapshot; A
    // settles as cancelled and B is not polluted.
    clickButton(m.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    expect(mocks.call.mock.calls[1][1].args.action).toBe("cancel");
    expect(mocks.call.mock.calls[1][1].args.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);
    await act(async () => { rejectA({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.textContent).not.toContain("Run canceled");
    expect(execButton()?.disabled).toBe(false);
  });

  it("ignore then unmount restores the operation and cancel on remount", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    clickButton(m.container, "Ignore result");
    await flush();

    // Unmount with the ignored operation live: it is kept in the
    // owner-isolated registry, and a remount with the same owner restores
    // it with its cancel control.
    act(() => m.unmount());
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    expect(m2.container.textContent).toContain("The command is still running on the target");

    // The restored operation is cancelled with its frozen snapshot.
    clickButton(m2.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    expect(mocks.call.mock.calls[1][1].args.action).toBe("cancel");
    expect(mocks.call.mock.calls[1][1].args.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);
    await act(async () => { rejectA({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m2.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
  });

  it("invalidates the in-flight request and resets target state on a same-owner target switch", async () => {
    let resolveExec: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveExec = resolve; }));
    const m = (mounted = render({
      kind: "docker-context",
      target: dockerTarget,
      requireSession: true,
      sessions: [{ id: "sess-1", name: "prod-host" }],
    }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    chooseSelectOption(m.container, "Managed session", "prod-host");
    clickButton(m.container, "Run");
    await flush();
    expect(m.container.textContent).toContain("Running…");

    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    act(() => m.root.render(createElement(InventoryTargetActions, {
      kind: "docker-context",
      target: otherTarget,
      ownerKey: "owner-a",
      requireSession: true,
      sessions: [{ id: "sess-1", name: "prod-host" }],
    })));
    await act(async () => { resolveExec({ output: "stale prod output\n", exitCode: 0 }); });
    await flush();

    expect(m.container.textContent).toContain("context/other");
    expect(m.container.textContent).not.toContain("stale prod output");
    expect(m.container.querySelector('[role="status"]')).toBeNull();
    expect(m.container.querySelector<HTMLInputElement>('input[aria-label="Containers"]')?.value).toBe("");
    expect(m.container.querySelector<HTMLButtonElement>('button[aria-label="Managed session"]')?.textContent).toBe("Choose session");
  });

  it("discards a stale response after the owner switches", async () => {
    let resolveExec: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveExec = resolve; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    expect(m.container.textContent).toContain("Running…");

    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await act(async () => { resolveExec({ output: "stale secret\n", exitCode: 0 }); });
    await flush();
    expect(m.container.textContent).not.toContain("stale secret");
    expect(m.container.querySelector('[role="status"]')).toBeNull();
  });

  it("marks non-executable targets without offering exec", () => {
    const m = (mounted = render({ kind: "kubernetes", target: { type: "context", name: "staging" } }));
    expect(m.container.textContent).toContain("This target does not support running commands");
    expect(m.container.querySelector('input[aria-label="Commands"]')).toBeNull();
  });

  it("does not evict another owner's live operation when many owners are active", async () => {
    mocks.call.mockImplementation(() => new Promise(() => {}));
    for (let index = 0; index < 33; index++) {
      const m = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: `owner-${index}` }));
      setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
      setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
      clickButton(m.container, "Run");
      await flush();
      act(() => m.unmount());
    }
    const m0 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-0" }));
    mounted = m0;
    await flush();
    expect(m0.container.textContent).toContain("Running…");
    const cancelButton = () => [...m0.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Cancel run");
    expect(cancelButton()).not.toBeUndefined();
    expect(cancelButton()?.disabled).toBe(false);
  });

  it("rejects a new exec visibly when the owner's live operations are at capacity", async () => {
    mocks.call.mockImplementation(() => new Promise(() => {}));
    for (let index = 0; index < 32; index++) {
      const target = { type: "context", name: `ctx-${index}`, dockerEndpoint: "ssh://ops@prod.example" };
      const m = mount(createElement(InventoryTargetActions, { kind: "docker-context", target, ownerKey: "owner-a" }));
      setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
      setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
      clickButton(m.container, "Run");
      await flush();
      act(() => m.unmount());
    }
    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    const m33 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" }));
    mounted = m33;
    setInputValue(m33.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m33.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m33.container, "Run");
    await flush();
    expect(m33.container.textContent).toContain("reached its operation record limit");
    expect(mocks.call).toHaveBeenCalledTimes(32);
  });

  it("an old settle does not delete a newer operation of the same owner", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>(() => {}));
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" }));
    mounted = m2;
    setInputValue(m2.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m2.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m2.container, "Run");
    await flush();
    act(() => m2.unmount());

    // op-1 settles; op-2 must remain tracked.
    await act(async () => { rejectA({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    const m3 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" }));
    mounted = m3;
    await flush();
    expect(m3.container.textContent).toContain("Running…");
  });

  it("restores the running notice and cancel/ignore entries on remount", async () => {
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>(() => {}));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    // The plain running operation is restored with its running notice and
    // both cancel and ignore entries.
    expect(m2.container.textContent).toContain("Running…");
    const cancelButton = () => [...m2.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Cancel run");
    const ignoreButton = () => [...m2.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Ignore result");
    expect(cancelButton()).not.toBeUndefined();
    expect(ignoreButton()).not.toBeUndefined();
    expect(cancelButton()?.disabled).toBe(false);
  });

  it("does not leak a late settle across owner or target switches", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    // Switch to owner-b and another target before A settles.
    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    act(() => m2.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-b" })));
    await act(async () => { resolveA({ output: "A-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(m2.container.textContent).not.toContain("A-SECRET");
  });

  it("does not show the ignored output after a natural settle", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    clickButton(m1.container, "Ignore result");
    await flush();
    act(() => m1.unmount());

    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    await act(async () => { resolveA({ output: "IGNORED-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(m2.container.textContent).not.toContain("IGNORED-SECRET");
    expect(m2.container.textContent).toContain("Command finished; the result was ignored");
    const execButton = () => [...m2.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);
    clickButton(m2.container, "Clear");
    await flush();
    expect(execButton()?.disabled).toBe(false);
  });

  it("clears settled result, failure, cancelled, ignoredDone, and production on owner/target switch", async () => {
    mocks.call.mockResolvedValue({ output: "SETTLED-A\n", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    await waitForRendered(() => expect(m.container.textContent).toContain("SETTLED-A"));

    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await flush();
    expect(m.container.textContent).not.toContain("SETTLED-A");
    expect(m.container.querySelector('[role="status"]')).toBeNull();
  });

  it("times out a permanently pending cancel into a retryable cancel-failed", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    // The cancel IPC never settles: the pending state times out into a
    // visible, retryable cancel-failed while the snapshot is retained.
    SetCancelTimeoutForTest(50);
    mocks.call.mockImplementationOnce(() => new Promise(() => {}));
    clickButton(m.container, "Cancel run");
    await flush();
    expect(m.container.textContent).toContain("Canceling…");
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 120)); });
    await flush();
    expect(m.container.textContent).toContain("Cancel failed:");
    const retryButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Retry cancel");
    expect(retryButton()).not.toBeUndefined();

    // Retry succeeds; the original exec settles as cancelled.
    mocks.call.mockResolvedValueOnce({});
    clickButton(m.container, "Retry cancel");
    await flush();
    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
  });

  it("does not leak an owner-only switched result after remount", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    // Remount to install the restore callback, then switch owner only.
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    act(() => m2.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await act(async () => { resolveA({ output: "A-OWNER-ONLY-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(m2.container.textContent).not.toContain("A-OWNER-ONLY-SECRET");
  });

  it("notifies all restore views of a settle, not just the last subscriber", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    // Two restore views of the same owner and target both receive the settle.
    const viewA = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    const viewB = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = viewB;
    await flush();
    await act(async () => { resolveA({ output: "shared result\n", exitCode: 0 }); });
    await flush();
    expect(viewA.container.textContent).toContain("shared result");
    expect(viewB.container.textContent).toContain("shared result");

    // Out-of-order unsubscribe: closing the first view does not affect the second.
    act(() => viewA.unmount());
    await flush();
    expect(viewB.container.textContent).toContain("shared result");
  });

  it("preserves the ignored-done notice when settling with no mounted view", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    clickButton(m1.container, "Ignore result");
    await flush();
    act(() => m1.unmount());

    // A settles naturally with no mounted view; the ignored-done notice is
    // preserved for the remount instead of being lost.
    await act(async () => { resolveA({ output: "ignored secret\n", exitCode: 0 }); });
    await flush();
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    expect(m2.container.textContent).toContain("Command finished; the result was ignored");
    expect(m2.container.textContent).not.toContain("ignored secret");
  });

  it("notifies a remounted view of a cancel timeout with a retry entry", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    let rejectCancel: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();

    // Send a permanently pending cancel, then unmount before it settles.
    // Long enough that a loaded machine still sees the pending state before the timeout fires.
    SetCancelTimeoutForTest(400);
    mocks.call.mockImplementationOnce(() => new Promise((_, reject) => { rejectCancel = reject; }));
    clickButton(m1.container, "Cancel run");
    await flush();
    act(() => m1.unmount());

    // The remounted view shows cancel-pending, then the timeout with retry.
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    expect(m2.container.textContent).toContain("Canceling…");
    await flushUntil(() => (m2.container.textContent ?? "").includes("Cancel failed:"), 400);
    expect(m2.container.textContent).toContain("Cancel failed:");
    const retryButton = () => [...m2.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Retry cancel");
    expect(retryButton()).not.toBeUndefined();

    // Retry succeeds; a late reject of the first cancel is ignored by the
    // operation-level sequence and does not clobber the retry state.
    mocks.call.mockResolvedValueOnce({});
    clickButton(m2.container, "Retry cancel");
    await flush();
    await act(async () => { rejectCancel(new Error("late cancel reject")); });
    await flush();
    expect(m2.container.textContent).toContain("Canceling…");
    expect(m2.container.textContent).not.toContain("Cancel failed:");

    // The original exec settles as cancelled.
    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m2.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
  });

  it("does not leak an owner-only switched failure after remount", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    // Remount to install the restore subscription, then switch owner only.
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    act(() => m2.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await act(async () => { rejectA(new Error("A-FAILURE-SECRET")); });
    await flush();
    expect(m2.container.textContent).not.toContain("A-FAILURE-SECRET");
    expect(m2.container.querySelector('[role="alert"]')).toBeNull();
  });

  it("does not leak an owner-only switched cancelled settle after remount", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    act(() => m2.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await act(async () => { rejectA({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(m2.container.textContent).not.toContain("Run canceled");
  });

  it("restores the original owner's outcome after switching back", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    // The settle lands while the remounted view is switched to owner B and
    // is not rendered there; switching back to owner A replays it.
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m2;
    await flush();
    act(() => m2.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await act(async () => { resolveA({ output: "A-RESTORED\n", exitCode: 0 }); });
    await flush();
    expect(m2.container.textContent).not.toContain("A-RESTORED");

    act(() => m2.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" })));
    await flush();
    expect(m2.container.textContent).toContain("A-RESTORED");
    expect(m2.container.textContent).toContain("Exit code 0");
  });

  it("restores a running operation under StrictMode double subscription", async () => {
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>(() => {}));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    // StrictMode replays effects: the first subscribe/unsubscribe cycle must
    // not detach the replayed subscription, and exec still happened once.
    const m2 = mount(createElement(StrictMode, null, createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" })));
    mounted = m2;
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(m2.container.textContent).toContain("Running…");
    const cancelButton = () => [...m2.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Cancel run");
    expect(cancelButton()).not.toBeUndefined();
    expect(cancelButton()?.disabled).toBe(false);
  });

  it("rejects at capacity without evicting an unconsumed outcome", async () => {
    mocks.call.mockResolvedValueOnce({ output: "KEPT-RESULT\n", exitCode: 0 });
    mocks.call.mockImplementation(() => new Promise(() => {}));
    // 31 never-settling operations plus one that settles and stays retained.
    for (let index = 0; index < 32; index++) {
      const target = { type: "context", name: `ctx-${index}`, dockerEndpoint: "ssh://ops@prod.example" };
      const m = mount(createElement(InventoryTargetActions, { kind: "docker-context", target, ownerKey: "owner-a" }));
      setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
      setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
      clickButton(m.container, "Run");
      await flush();
      act(() => m.unmount());
    }
    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    const m33 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" }));
    mounted = m33;
    setInputValue(m33.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m33.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m33.container, "Run");
    await flush();
    expect(m33.container.textContent).toContain("reached its operation record limit");
    expect(mocks.call).toHaveBeenCalledTimes(32);

    // The retained outcome was not evicted: its target still replays it.
    const keptTarget = { type: "context", name: "ctx-0", dockerEndpoint: "ssh://ops@prod.example" };
    const m0 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: keptTarget, ownerKey: "owner-a" }));
    mounted = m0;
    await flush();
    expect(m0.container.textContent).toContain("KEPT-RESULT");
  });

  it("does not open the production dialog for a stale owner-only challenge", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "uname -a");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    // The challenge lands after an owner-only switch: it only ends the
    // original operation and never opens B's dialog.
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await act(async () => { rejectA(challengeFor("A-PRODUCTION-SECRET")); });
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(document.body.textContent).not.toContain("A-PRODUCTION-SECRET");
    expect(document.body.textContent).not.toContain("uname -a");

    // Switching back to owner A shows no dialog and no retained record.
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" })));
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(document.body.textContent).not.toContain("A-PRODUCTION-SECRET");
  });

  it("does not open the production dialog for a stale target-switch challenge", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "uname -a");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    // The challenge lands after switching target: it ends the original
    // operation without opening the dialog on the new target's page.
    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" })));
    await act(async () => { rejectA(challengeFor("A-TARGET-SECRET")); });
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(m.container.textContent).not.toContain("A-TARGET-SECRET");
  });

  it("binds the dialog and its retry to the original launch snapshot", async () => {
    let rejectA: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectA = reject; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "uname -a");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();

    // Edit both inputs while the exec is in flight; the challenge binds the
    // dialog to the frozen launch, not to the page's current inputs.
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "rm -rf /");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "other");
    await act(async () => { rejectA(challenge()); });
    await flush();

    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain("uname -a");
    expect(dialog?.textContent).not.toContain("rm -rf");

    const input = document.body.querySelector<HTMLInputElement>('input[aria-label="Enter the environment name production"]');
    setInputValue(input!, "production");
    const confirm = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes("Confirm Run"));
    act(() => confirm!.click());
    await flush();

    expect(mocks.call).toHaveBeenCalledTimes(2);
    const retry = mocks.call.mock.calls[1][1].args;
    expect(retry.command).toEqual(["uname", "-a"]);
    expect(retry.container).toBe("web");
    expect(retry.confirmation).toEqual({
      confirmed: true,
      targetSetHash: "a".repeat(64),
      commandHash: "b".repeat(64),
      environmentNames: ["production"],
    });
    expect(retry.operationId).not.toBe(mocks.call.mock.calls[0][1].args.operationId);
  });

  it("shares one operation across same-target views and blocks the second exec", async () => {
    mocks.call.mockImplementation(() => new Promise(() => {}));
    const viewA = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    const viewB = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = viewB;
    await flush();
    setInputValue(viewA.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(viewA.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(viewA.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);

    // B was mounted before the launch: it adopts the same operation with
    // the running notice, and its execute entry is blocked — the second
    // exec never reaches the store's pre-IPC rejection.
    expect(viewB.container.textContent).toContain("Running…");
    const execButton = () => [...viewB.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);
    setInputValue(viewB.container.querySelector('input[aria-label="Commands"]')!, "false");
    setInputValue(viewB.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(viewB.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(viewA.container.textContent).toContain("Running…");
  });

  it("tracks two operations on different targets through out-of-order settle and unmount", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    let resolveB: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveB = resolve; }));
    const otherTarget = { type: "context", name: "other", dockerEndpoint: "ssh://ops@other.example" };
    const m2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" }));
    setInputValue(m2.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m2.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m2.container, "Run");
    await flush();
    act(() => m2.unmount());

    // B settles first, then A; both outcomes are retained per identity.
    await act(async () => { resolveB({ output: "B-OUT\n", exitCode: 0 }); });
    await flush();
    await act(async () => { resolveA({ output: "A-OUT\n", exitCode: 0 }); });
    await flush();

    // Remount in reverse order: each target replays only its own outcome.
    const m2b = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: otherTarget, ownerKey: "owner-a" }));
    mounted = m2b;
    await flush();
    expect(m2b.container.textContent).toContain("B-OUT");
    expect(m2b.container.textContent).not.toContain("A-OUT");
    act(() => m2b.unmount());
    const m1b = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = m1b;
    await flush();
    expect(m1b.container.textContent).toContain("A-OUT");
    expect(m1b.container.textContent).not.toContain("B-OUT");
  });

  it("replays a settled outcome to sequential remounts until cleared", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    clickButton(m1.container, "Ignore result");
    await flush();
    act(() => m1.unmount());

    // A settles naturally with no mounted view; every remount replays the
    // done notice until a user explicitly clears it.
    await act(async () => { resolveA({ output: "ignored secret\n", exitCode: 0 }); });
    await flush();
    const view1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    await flush();
    expect(view1.container.textContent).toContain("Command finished; the result was ignored");
    act(() => view1.unmount());

    const view2 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = view2;
    await flush();
    expect(view2.container.textContent).toContain("Command finished; the result was ignored");
    expect(view2.container.textContent).not.toContain("ignored secret");
    const execButton = () => [...view2.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);

    clickButton(view2.container, "Clear");
    await flush();
    expect(view2.container.textContent).not.toContain("Command finished");
    expect(execButton()?.disabled).toBe(false);
    act(() => view2.unmount());

    const view3 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = view3;
    await flush();
    expect(view3.container.textContent).not.toContain("Command finished");
  });

  it("keeps the done notice across a StrictMode remount", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    clickButton(m1.container, "Ignore result");
    await flush();
    act(() => m1.unmount());

    // The StrictMode effect replay must not consume the retained outcome.
    await act(async () => { resolveA({ output: "ignored secret\n", exitCode: 0 }); });
    await flush();
    const m = mount(createElement(StrictMode, null, createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" })));
    mounted = m;
    await flush();
    expect(m.container.textContent).toContain("Command finished; the result was ignored");
    const execButton = () => [...m.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(execButton()?.disabled).toBe(true);
  });

  it("does not revive a cleared outcome after switch-back", async () => {
    mocks.call.mockResolvedValue({ output: "CLEARED-SECRET\n", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    await waitForRendered(() => expect(m.container.textContent).toContain("CLEARED-SECRET"));

    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.textContent).not.toContain("CLEARED-SECRET");

    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-b" })));
    await flush();
    act(() => m.root.render(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" })));
    await flush();
    expect(m.container.textContent).not.toContain("CLEARED-SECRET");
    expect(m.container.querySelector('[role="status"]')).toBeNull();
  });

  it("notifies every view when the operation is ignored", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    act(() => m1.unmount());

    const viewA = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    const viewB = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = viewB;
    await flush();
    expect(viewA.container.textContent).toContain("Running…");
    expect(viewB.container.textContent).toContain("Running…");

    // Ignore is operation-level: both views show the ignored state and the
    // ignore entry is gone from both.
    clickButton(viewA.container, "Ignore result");
    await flush();
    const note = (container: HTMLElement) => container.querySelector('[role="note"]')?.textContent;
    expect(note(viewA.container)).toContain("The command is still running on the target");
    expect(note(viewB.container)).toContain("The command is still running on the target");
    const ignoreButton = (container: HTMLElement) => [...container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Ignore result");
    expect(ignoreButton(viewA.container)).toBeUndefined();
    expect(ignoreButton(viewB.container)).toBeUndefined();

    // The settle is ignored for both views: done without output.
    await act(async () => { resolveA({ output: "IGNORED-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(viewA.container.textContent).not.toContain("IGNORED-SECRET");
    expect(viewB.container.textContent).not.toContain("IGNORED-SECRET");
    expect(note(viewA.container)).toContain("Command finished");
    expect(note(viewB.container)).toContain("Command finished");
  });

  it("keeps the ignored latch through a failed cancel and hides the natural result", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    clickButton(m.container, "Ignore result");
    await flush();

    // The cancel fails; the ignored latch must survive the cancel state.
    mocks.call.mockRejectedValueOnce(new Error("cancel unavailable"));
    clickButton(m.container, "Cancel run");
    await flush();
    expect(m.container.textContent).toContain("Cancel failed:");

    // The command then completes naturally: the output stays hidden and
    // the ignored-done notice shows.
    await act(async () => { resolveA({ output: "IGNORED-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(m.container.textContent).not.toContain("IGNORED-SECRET");
    expect(m.container.textContent).not.toContain("Exit code 0");
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Command finished; the result was ignored");
  });

  it("keeps the ignored latch when the command completes while a cancel is pending", async () => {
    vi.useFakeTimers();
    try {
      let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
      mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
      const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
      setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
      setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
      clickButton(m.container, "Run");
      await flush();
      clickButton(m.container, "Ignore result");
      await flush();
      SetCancelTimeoutForTest(50);
      mocks.call.mockImplementationOnce(() => new Promise(() => {}));
      clickButton(m.container, "Cancel run");
      await flush();
      expect(m.container.textContent).toContain("Canceling…");

      // The command completes naturally before the cancel settles; the late
      // cancel timeout must not disturb the ignored outcome.
      await act(async () => { resolveA({ output: "IGNORED-SECRET\n", exitCode: 0 }); });
      await flush();
      expect(m.container.textContent).not.toContain("IGNORED-SECRET");
      expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Command finished; the result was ignored");
      await act(async () => { await vi.advanceTimersByTimeAsync(60); });
      await flush();
      expect(m.container.textContent).toContain("Command finished; the result was ignored");
      expect(m.container.textContent).not.toContain("IGNORED-SECRET");
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the ignored latch through a cancel timeout and hides the natural result", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    clickButton(m.container, "Ignore result");
    await flush();
    SetCancelTimeoutForTest(50);
    mocks.call.mockImplementationOnce(() => new Promise(() => {}));
    clickButton(m.container, "Cancel run");
    await flush();
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 120)); });
    await flush();
    expect(m.container.textContent).toContain("Cancel failed:");

    // The command then completes naturally: the output stays hidden and
    // the ignored-done notice shows.
    await act(async () => { resolveA({ output: "IGNORED-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(m.container.textContent).not.toContain("IGNORED-SECRET");
    expect(m.container.textContent).not.toContain("Exit code 0");
    expect(m.container.querySelector('[role="note"]')?.textContent).toContain("Command finished; the result was ignored");
  });

  it("keeps the ignored latch across restore and multiple views through a failed cancel", async () => {
    let resolveA: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveA = resolve; }));
    const m1 = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    setInputValue(m1.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m1.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m1.container, "Run");
    await flush();
    clickButton(m1.container, "Ignore result");
    await flush();
    act(() => m1.unmount());

    // The restored operation keeps the latch on every view.
    const viewA = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    const viewB = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = viewB;
    await flush();
    const note = (container: HTMLElement) => container.querySelector('[role="note"]')?.textContent;
    expect(note(viewA.container)).toContain("The command is still running on the target");
    expect(note(viewB.container)).toContain("The command is still running on the target");

    // A cancel from one view fails; the natural result stays hidden on all.
    mocks.call.mockRejectedValueOnce(new Error("cancel unavailable"));
    clickButton(viewB.container, "Cancel run");
    await flush();
    expect(viewB.container.textContent).toContain("Cancel failed:");
    await act(async () => { resolveA({ output: "IGNORED-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(viewA.container.textContent).not.toContain("IGNORED-SECRET");
    expect(viewB.container.textContent).not.toContain("IGNORED-SECRET");
    expect(note(viewA.container)).toContain("Command finished; the result was ignored");
    expect(note(viewB.container)).toContain("Command finished; the result was ignored");
  });

  it("adopts a sibling's launch with full control and clears the pre-IPC error on settle", async () => {
    let rejectExec: (reason: unknown) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((_, reject) => { rejectExec = reject; }));
    const viewA = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    const viewB = mount(createElement(InventoryTargetActions, { kind: "docker-context", target: dockerTarget, ownerKey: "owner-a" }));
    mounted = viewB;
    await flush();
    // B shows a pre-IPC validation error first.
    setInputValue(viewB.container.querySelector('input[aria-label="Commands"]')!, "true");
    clickButton(viewB.container, "Run");
    await flush();
    expect(viewB.container.textContent).toContain("Enter a container name");

    // A launches; B adopts the operation with running/cancel/ignore control.
    setInputValue(viewA.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(viewA.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(viewA.container, "Run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(1);
    expect(viewB.container.textContent).toContain("Running…");
    const cancelButton = (container: HTMLElement) => [...container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Cancel run");
    const ignoreButton = (container: HTMLElement) => [...container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Ignore result");
    const execButton = () => [...viewB.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === "Run");
    expect(cancelButton(viewB.container)).not.toBeUndefined();
    expect(ignoreButton(viewB.container)).not.toBeUndefined();
    expect(execButton()?.disabled).toBe(true);

    // The launcher unmounts; the survivor keeps control and cancels with
    // the frozen snapshot.
    act(() => viewA.unmount());
    await flush();
    expect(viewB.container.textContent).toContain("Running…");
    clickButton(viewB.container, "Cancel run");
    await flush();
    expect(mocks.call).toHaveBeenCalledTimes(2);
    expect(mocks.call.mock.calls[1][1].args.operationId).toBe(mocks.call.mock.calls[0][1].args.operationId);

    // The settle shows the outcome on the survivor and clears the stale
    // pre-IPC error; the two never coexist.
    await act(async () => { rejectExec({ code: "io", message: "Run canceled", detail: { cancelled: true } }); });
    await flush();
    expect(viewB.container.querySelector('[role="note"]')?.textContent).toContain("Run canceled");
    expect(viewB.container.textContent).not.toContain("Enter a container name");
  });

  it("replaces the current outcome on a new launch without clearing", async () => {
    mocks.call.mockResolvedValueOnce({ output: "A-RESULT\n", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    await waitForRendered(() => expect(m.container.textContent).toContain("A-RESULT"));

    // Launch B without clearing A's outcome: the new launch acks the old
    // current outcome, so it is not shown while B runs.
    let resolveB: (value: { output: string; exitCode: number }) => void = () => {};
    mocks.call.mockImplementationOnce(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveB = resolve; }));
    clickButton(m.container, "Run");
    await flush();
    expect(m.container.textContent).toContain("Running…");
    expect(m.container.querySelector('[role="status"]')).toBeNull();
    expect(m.container.textContent).not.toContain("A-RESULT");

    // B settles; clearing B's outcome does not revive A's.
    await act(async () => { resolveB({ output: "B-RESULT\n", exitCode: 0 }); });
    await flush();
    expect(m.container.textContent).toContain("B-RESULT");
    expect(m.container.textContent).not.toContain("A-RESULT");
    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.querySelector('[role="status"]')).toBeNull();
    expect(m.container.textContent).not.toContain("B-RESULT");
    expect(m.container.textContent).not.toContain("A-RESULT");
  });

  it("clears each outcome sequentially without reviving older ones", async () => {
    mocks.call.mockResolvedValueOnce({ output: "FIRST\n", exitCode: 0 });
    mocks.call.mockResolvedValueOnce({ output: "SECOND\n", exitCode: 0 });
    const m = (mounted = render({ kind: "docker-context", target: dockerTarget }));
    setInputValue(m.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(m.container.querySelector('input[aria-label="Containers"]')!, "web");
    clickButton(m.container, "Run");
    await flush();
    await waitForRendered(() => expect(m.container.textContent).toContain("FIRST"));
    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.textContent).not.toContain("FIRST");

    clickButton(m.container, "Run");
    await flush();
    await waitForRendered(() => expect(m.container.textContent).toContain("SECOND"));
    expect(m.container.textContent).not.toContain("FIRST");
    clickButton(m.container, "Clear");
    await flush();
    expect(m.container.textContent).not.toContain("SECOND");
    expect(m.container.textContent).not.toContain("FIRST");
  });
});
