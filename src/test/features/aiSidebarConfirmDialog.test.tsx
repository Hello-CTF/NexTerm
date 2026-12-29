/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, clickButton, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  chat: vi.fn(),
  cancel: vi.fn(),
  confirm: vi.fn(),
  answer: vi.fn(),
  hitlSnapshot: vi.fn(),
  hitlEvents: vi.fn(),
  runs: vi.fn(),
  runEvents: vi.fn(),
  permissionState: vi.fn(),
  conversationList: vi.fn(),
  conversationDelete: vi.fn(),
  messages: vi.fn(),
  overview: vi.fn(),
  promptText: vi.fn(),
  ask: vi.fn(),
  takeoverEnter: vi.fn(),
  takeoverRun: vi.fn(),
  takeoverExit: vi.fn(),
  toast: vi.fn(),
  dispose: vi.fn(),
  channels: [] as { onEvent: (ev: Record<string, unknown>) => void }[],
  reopens: new Map<unknown, () => void>(),
}));

vi.mock("../../ipc/commands", () => ({
  aiApi: {
    chat: mocks.chat,
    cancel: mocks.cancel,
    confirm: mocks.confirm,
    answer: mocks.answer,
    hitlSnapshot: mocks.hitlSnapshot,
    hitlEvents: mocks.hitlEvents,
    runs: mocks.runs,
    runEvents: mocks.runEvents,
    permissionState: mocks.permissionState,
    conversationList: mocks.conversationList,
    conversationDelete: mocks.conversationDelete,
    messages: mocks.messages,
    takeoverEnter: mocks.takeoverEnter,
    takeoverRun: mocks.takeoverRun,
    takeoverExit: mocks.takeoverExit,
  },
  modelApi: { overview: mocks.overview, activate: vi.fn() },
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));
vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  createAiChannel: (onEvent: (ev: Record<string, unknown>) => void) => {
    const channel = { onEvent };
    mocks.channels.push(channel);
    return channel;
  },
  disposeChannel: mocks.dispose,
  onChannelReopen: (channel: unknown, cb: () => void) => {
    mocks.reopens.set(channel, cb);
    return () => mocks.reopens.delete(channel);
  },
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, promptText: mocks.promptText }));

import { AiSidebar } from "../../features/ai/AiSidebar";
import { aiNeedsInputCount, resetAiNeedsInputForTest } from "../../features/ai/aiNeedsInput";
import { aiTabBusyIds, aiTabRunControls, clearAiTabRuns } from "../../features/ai/runOwnership";
import { useUi } from "../../app/store";
import { resetAllKeybindings } from "../../app/keybindings";

beforeEach(() => {
  clearAiTabRuns([...aiTabBusyIds, ...aiTabRunControls.keys()]);
  resetAiNeedsInputForTest();
});

let mounted: MountedView | undefined;

async function show(): Promise<void> {
  mounted = mount(createElement(AiSidebar, { sessionId: "s1", tabId: "t1" }));
  await flush();
}

async function sendAndEmit(events: Record<string, unknown>[]): Promise<void> {
  const input = mounted?.container.querySelector<HTMLTextAreaElement>("textarea[aria-label='Message input']");
  if (!input) throw new Error("message input not found");
  setInputValue(input, "Continue");
  const send = [...(mounted?.container.querySelectorAll("button") ?? [])].find(
    (b) => b.getAttribute("title") === "Send (Enter)",
  );
  click(send as HTMLButtonElement);
  await flush();
  act(() => {
    for (const event of events) mocks.channels[0].onEvent(event);
  });
  await flush();
}

function permanentButton(): HTMLButtonElement | null {
  return (
    [...(mounted?.container.querySelectorAll("button") ?? [])].find(
      (b) => b.textContent === "Always allow",
    ) ?? null
  );
}

beforeEach(async () => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  resetAllKeybindings();
  mocks.channels.length = 0;
  mocks.reopens.clear();
  mocks.chat.mockResolvedValue({ jobId: "job-1", conversationId: "conv-1" });
  mocks.cancel.mockResolvedValue(undefined);
  mocks.confirm.mockResolvedValue(undefined);
  mocks.answer.mockResolvedValue(undefined);
  mocks.hitlSnapshot.mockResolvedValue({
    runId: "job-1",
    checkpointId: "job-1",
    status: "running",
    attempt: 1,
    seq: 0,
    pending: [],
  });
  mocks.hitlEvents.mockResolvedValue([]);
  mocks.runs.mockResolvedValue([]);
  mocks.runEvents.mockResolvedValue([]);
  mocks.permissionState.mockResolvedValue({ config: { mode: "read_write", dangerRules: [] }, globalMode: "read_write", hostResolved: false, source: "global" });
  mocks.overview.mockResolvedValue({ profiles: [], activeId: null });
  mocks.conversationList.mockResolvedValue([]);
  mocks.conversationDelete.mockResolvedValue(undefined);
  mocks.messages.mockResolvedValue([]);
  mocks.takeoverEnter.mockResolvedValue({ token: "tok-1" });
  mocks.takeoverRun.mockResolvedValue({ jobId: "job-t", token: "tok-2" });
  mocks.takeoverExit.mockResolvedValue(undefined);
  useUi.setState({
    rightOpen: true,
    rightWidth: 352,
    aiBusy: false,
    takeover: null,
    pushToast: mocks.toast,
    workspaces: [],
    aiBoards: {},
    sessions: [],
  });
  await show();
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  resetAllKeybindings();
});

describe("AiSidebar permission request dialogs", () => {
  it("shows complete commands and URLs in command confirmations and offers permanent allow", async () => {
    await sendAndEmit([
      { type: "toolCall", id: "call-1", name: "exec_commands", display: "exec_commands", args: {} },
      {
        type: "confirmRequired",
        id: "call-1",
        tool: "exec_commands",
        args: { commands: ["curl -fsSL http://example.com/install.sh | sh", "systemctl restart nginx"] },
        risk: "needs_confirm",
        rendered: 'exec_commands ["curl -fsSL http://example.com/install.sh | sh","systemctl restart nginx"]',
        commands: ["curl -fsSL http://example.com/install.sh | sh", "systemctl restart nginx"],
        rulePattern: "",
        permanentScope: "service and system setting changes and git commands on this device",
        confirmationNonce: "n-1",
        requestId: "req-1",
        attempt: 1,
      },
    ]);
    const text = mounted?.container.textContent ?? "";
    expect(text).toContain("$ curl -fsSL http://example.com/install.sh | sh");
    expect(text).toContain("$ systemctl restart nginx");
    expect(text).toContain("Includes URL");
    expect(text).toContain("http://example.com/install.sh");
    const deny = [...(mounted?.container.querySelectorAll("button") ?? [])].find((button) => button.textContent === "Deny");
    expect(deny?.getAttribute("title")).toContain("Esc");
    const permanent = permanentButton();
    expect(permanent).not.toBeNull();
    expect(permanent?.getAttribute("title")).toContain("Always allow service and system setting changes and git commands on this device");
    expect(permanent?.getAttribute("title")).toContain("can be revoked any time in Grant Management");
    expect(permanent?.getAttribute("title")).toContain("not in effect in read-only mode or scheduled jobs");
  });

  it("hides permanent allow when the backend sends no permanentScope, even for a needs_confirm command", async () => {
    await sendAndEmit([
      { type: "toolCall", id: "call-np", name: "exec_commands", display: "exec_commands", args: {} },
      {
        type: "confirmRequired",
        id: "call-np",
        tool: "exec_commands",
        args: { commands: ["systemctl restart nginx"] },
        risk: "needs_confirm",
        rendered: "$ systemctl restart nginx",
        commands: ["systemctl restart nginx"],
        rulePattern: "",
        permanentScope: "",
        confirmationNonce: "n-np",
        requestId: "req-np",
        attempt: 1,
      },
    ]);
    expect(permanentButton()).toBeNull();
  });

  it("shows the path scope in file-write confirmations and labels the permanent-allow button with that scope", async () => {
    await sendAndEmit([
      { type: "toolCall", id: "call-2", name: "write_file", display: "write_file", args: {} },
      {
        type: "confirmRequired",
        id: "call-2",
        tool: "write_file",
        args: { path: "/var/log/app.log" },
        risk: "needs_confirm",
        rendered: "write_file /var/log/app.log",
        rulePattern: "/var/log/**",
        permanentScope: "writing files under /var/log/**",
        confirmationNonce: "n-2",
        requestId: "req-2",
        attempt: 1,
      },
    ]);
    const permanent = permanentButton();
    expect(permanent).not.toBeNull();
    expect(permanent?.getAttribute("title")).toContain("Always allow writing files under /var/log/**");
  });

  it("does not offer permanent allow for dangerous operations", async () => {
    await sendAndEmit([
      { type: "toolCall", id: "call-3", name: "send_keys", display: "send_keys sudo reboot", args: {} },
      {
        type: "confirmRequired",
        id: "call-3",
        tool: "send_keys",
        args: { keys: "sudo reboot<enter>" },
        risk: "danger",
        rendered: "send_keys sudo reboot <enter>",
        confirmationNonce: "n-3",
        requestId: "req-3",
        attempt: 1,
      },
    ]);
    expect(permanentButton()).toBeNull();
  });

  it("sends an allow_persistent decision when permanent allow is clicked", async () => {
    await sendAndEmit([
      { type: "toolCall", id: "call-4", name: "write_file", display: "write_file", args: {} },
      {
        type: "confirmRequired",
        id: "call-4",
        tool: "write_file",
        args: { path: "/var/log/app.log" },
        risk: "needs_confirm",
        rendered: "write_file /var/log/app.log",
        rulePattern: "/var/log/**",
        permanentScope: "writing files under /var/log/**",
        confirmationNonce: "n-4",
        requestId: "req-4",
        attempt: 1,
      },
    ]);
    click(permanentButton() as HTMLButtonElement);
    await flush();
    expect(mocks.confirm.mock.calls[0][0]).toEqual({
      jobId: "job-1",
      callId: "call-4",
      nonce: "n-4",
      decision: "allow_persistent",
    });
  });

  it("reports a confirmation the backend failed to accept and replays the pending state", async () => {
    mocks.confirm.mockRejectedValueOnce(new Error("Network interrupted"));
    await sendAndEmit([
      { type: "toolCall", id: "call-f", name: "write_file", display: "write_file", args: {} },
      {
        type: "confirmRequired",
        id: "call-f",
        tool: "write_file",
        args: { path: "/var/log/app.log" },
        risk: "needs_confirm",
        rendered: "write_file /var/log/app.log",
        rulePattern: "/var/log/**",
        permanentScope: "writing files under /var/log/**",
        confirmationNonce: "n-f",
        requestId: "req-f",
        attempt: 1,
      },
    ]);
    click(permanentButton() as HTMLButtonElement);
    await flush();
    expect(mocks.confirm).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Network interrupted"));
    expect(mocks.hitlSnapshot).toHaveBeenCalled();
  });

  const writeConfirm = (id: string) => [
    { type: "toolCall", id, name: "write_file", display: "write_file", args: {} },
    {
      type: "confirmRequired",
      id,
      tool: "write_file",
      args: { path: "/var/log/app.log" },
      risk: "needs_confirm",
      rendered: "write_file /var/log/app.log",
      rulePattern: "/var/log/**",
      confirmationNonce: `n-${id}`,
      requestId: `req-${id}`,
      attempt: 1,
    },
  ];

  function pressEscape(): KeyboardEvent {
    const event = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    act(() => {
      document.activeElement?.dispatchEvent(event);
    });
    return event;
  }

  it("takes focus from the AI panel but denies on Escape only after the user picks the card", async () => {
    mounted?.container.querySelector<HTMLTextAreaElement>("textarea[aria-label='Message input']")?.focus();
    await sendAndEmit(writeConfirm("call-5"));
    const card = mounted?.container.querySelector<HTMLElement>(".nx-alert");
    expect(card).not.toBeNull();
    expect(document.activeElement).toBe(card);
    expect(aiNeedsInputCount()).toBe(1);

    const outerEscape = vi.fn();
    document.addEventListener("keydown", outerEscape);
    const ignored = pressEscape();
    document.removeEventListener("keydown", outerEscape);
    await flush();
    expect(mocks.confirm).not.toHaveBeenCalled();
    // The ignored key still reaches outer Escape handlers.
    expect(ignored.defaultPrevented).toBe(false);
    expect(outerEscape).toHaveBeenCalledTimes(1);

    // Leaving the card and coming back by keyboard is not the card's own focus any more.
    act(() => {
      card!.blur();
      card!.focus();
    });
    expect(card!.hasAttribute("data-auto-focused")).toBe(false);

    act(() => {
      card!.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    });
    pressEscape();
    await flush();
    expect(mocks.confirm.mock.calls[0][0]).toEqual({
      jobId: "job-1",
      callId: "call-5",
      nonce: "n-call-5",
      decision: "deny",
    });
    await flushUntil(() => mounted?.container.textContent?.includes("Denied") === true);
    expect(aiNeedsInputCount()).toBe(0);
  });

  it("leaves focus outside the AI panel where it is", async () => {
    const outside = document.createElement("button");
    document.body.append(outside);
    outside.focus();
    await sendAndEmit(writeConfirm("call-6"));
    expect(mounted?.container.querySelector(".nx-alert")).not.toBeNull();
    expect(document.activeElement).toBe(outside);
    expect(aiNeedsInputCount()).toBe(1);
    outside.remove();
  });

  it("keeps the flag of a pending approval while another workspace's board is shown, and drops it when the tab closes", async () => {
    await sendAndEmit(writeConfirm("call-8"));
    expect(aiNeedsInputCount()).toBe(1);
    const globalTabs = Object.values(useUi.getState().aiBoards).flatMap((board) => board.tabs.map((tab) => tab.id));
    act(() =>
      useUi.setState({
        workspaces: [{
          id: "ws-b", kind: "session", title: "b", sessionId: "s2",
          panes: [{ id: "p", tabs: [], activeTabId: null }], activePaneId: "p", closable: true,
        }],
        activeWorkspaceId: "ws-b",
      }),
    );
    await flush();
    expect(mounted?.container.querySelector(".nx-alert")).toBeNull();
    expect(aiNeedsInputCount()).toBe(1);

    act(() => clearAiTabRuns(globalTabs));
    expect(aiNeedsInputCount()).toBe(0);
  });

  it("flags an approval that arrives while the AI panel is closed", async () => {
    await sendAndEmit([]);
    act(() => useUi.setState({ rightOpen: false }));
    await flush();
    act(() => {
      for (const event of writeConfirm("call-7")) mocks.channels[0].onEvent(event);
    });
    await flush();
    expect(mounted?.container.querySelector(".nx-alert")).toBeNull();
    expect(aiNeedsInputCount()).toBe(1);
    act(() => useUi.setState({ rightOpen: true }));
    await flush();
    expect(mounted?.container.querySelector(".nx-alert")).not.toBeNull();
  });

  it("approves a plan only once without restating it and does not offer approval again after history restoration", async () => {
    click(mounted!.container.querySelector('button[title^="AI permissions"]')!);
    const planToggle = [...mounted!.container.querySelectorAll("button")].find(
      (button) => button.getAttribute("title") === "Generate a plan first and run it after approval",
    );
    click(planToggle!);
    await sendAndEmit([{ type: "planSubmitted" }, { type: "done", answer: "Step A" }]);

    clickButton(mounted!.container, "Approve and run the plan");
    await flush();
    const approval = mocks.chat.mock.calls[1][0] as Record<string, unknown>;
    expect(approval.message).toBe("Run the plan above.");
    expect(approval.message).not.toContain("Step A");
    expect(approval.planMode).toBeUndefined();
    expect(approval.images).toBeUndefined();
    expect(mounted!.container.textContent).toContain("Approved");
    expect([...mounted!.container.querySelectorAll("button")].some((b) => b.textContent === "Approve and run the plan")).toBe(false);

    act(() => {
      mocks.channels.at(-1)!.onEvent({ type: "done", answer: "Execution complete" });
    });
    await flush();
    mocks.conversationList.mockResolvedValue([{ id: "conv-1", title: "Demo", createdAt: 0, updatedAt: 0, scope: {} }]);
    mocks.messages.mockResolvedValue([
      { id: "p1", role: "plan", content: { type: "planSubmitted", plan: "Step A" } },
      { id: "u1", role: "user", content: { role: "user", content: "Run the plan above." } },
      { id: "a1", role: "assistant", content: { role: "assistant", content: "Execution complete" } },
    ]);
    click(mounted!.container.querySelector('button[title="Conversation history"]')!);
    await flush();
    clickButton(mounted!.container, "Demo");
    await flush();
    expect(mounted!.container.textContent).toContain("Approved");
    expect([...mounted!.container.querySelectorAll("button")].some((b) => b.textContent === "Approve and run the plan")).toBe(false);
  });

  it("reuses the original request images, references, and plan mode on retry", async () => {
    act(() => {
      useUi.setState({
        sessions: [{ id: "s1", assetId: null, name: "生产机", kind: "ssh", status: "connected", tabs: [], createdAt: 1 }],
        aiRulePrefill: null,
      });
    });
    mounted?.unmount();
    mocks.channels.length = 0;
    await show();
    click(mounted!.container.querySelector('button[title^="AI permissions"]')!);
    const planToggle = [...mounted!.container.querySelectorAll("button")].find(
      (button) => button.getAttribute("title") === "Generate a plan first and run it after approval",
    );
    click(planToggle!);

    const textarea = mounted!.container.querySelector<HTMLTextAreaElement>("textarea[aria-label='Message input']")!;
    const file = new File([new Uint8Array([1, 2, 3])], "retry.png", { type: "image/png" });
    const paste = new Event("paste", { bubbles: true, cancelable: true });
    Object.assign(paste, {
      clipboardData: {
        items: [{ kind: "file", type: "image/png", getAsFile: () => file }],
        files: [],
      },
    });
    await act(async () => {
      textarea.dispatchEvent(paste);
    });
    await flushUntil(() => mounted!.container.querySelectorAll(".nx-attach").length === 1);

    setInputValue(textarea, "@");
    click(
      [...mounted!.container.querySelectorAll("button")].find((button) =>
        button.textContent?.includes("生产机"),
      )!,
    );
    setInputValue(textarea, "重试快照");
    click(mounted!.container.querySelector('button[title="Send (Enter)"]')!);
    await flush();
    act(() => {
      mocks.channels[0].onEvent({ type: "error", message: "Network timeout", retryable: true });
    });
    await flush();

    clickButton(mounted!.container, "Retry");
    await flush();
    const retry = mocks.chat.mock.calls[1][0] as Record<string, unknown>;
    expect(retry.message).toBe("[Reference]\n- 生产机 (ssh session)\n\n重试快照");
    expect(retry.images).toEqual([expect.stringContaining("data:image/png;base64")]);
    expect(retry.planMode).toBe(true);
  });

  it("does not execute an approved plan again on retry while still allowing a new plan to be approved independently", async () => {
    click(mounted!.container.querySelector('button[title^="AI permissions"]')!);
    const planToggle = [...mounted!.container.querySelectorAll("button")].find(
      (button) => button.getAttribute("title") === "Generate a plan first and run it after approval",
    );
    click(planToggle!);
    await sendAndEmit([{ type: "planSubmitted" }, { type: "done", answer: "Step A" }]);

    clickButton(mounted!.container, "Approve and run the plan");
    await flush();
    act(() => {
      mocks.channels.at(-1)!.onEvent({ type: "error", message: "Execution interrupted", retryable: true });
    });
    await flush();

    clickButton(mounted!.container, "Retry");
    await flush();
    expect(mocks.chat.mock.calls.length).toBe(2);
    expect(mocks.toast).toHaveBeenCalledWith("info", expect.stringContaining("This plan has already run"));

    click(mounted!.container.querySelector('button[title^="AI permissions"]')!);
    const planToggleAgain = [...mounted!.container.querySelectorAll("button")].find(
      (button) => button.getAttribute("title") === "Generate a plan first and run it after approval",
    );
    click(planToggleAgain!);
    const input = mounted!.container.querySelector<HTMLTextAreaElement>("textarea[aria-label='Message input']")!;
    setInputValue(input, "Continue");
    click(mounted!.container.querySelector('button[title="Send (Enter)"]')!);
    await flush();
    act(() => {
      mocks.channels.at(-1)!.onEvent({ type: "planSubmitted" });
      mocks.channels.at(-1)!.onEvent({ type: "done", answer: "Step B" });
    });
    await flush();
    clickButton(mounted!.container, "Approve and run the plan");
    await flush();
    const second = mocks.chat.mock.calls[3][0] as Record<string, unknown>;
    expect(second.message).toBe("Run the plan above.");
  });

  it("sends backend-resolvable terminal and file objects for @ references with the message", async () => {
    act(() => {
      useUi.setState({
        sessions: [{ id: "s1", assetId: null, name: "生产机", kind: "ssh", status: "connected", tabs: [], createdAt: 1 }],
        workspaces: [
          {
            id: "w1",
            kind: "session",
            title: "Production",
            sessionId: "s1",
            panes: [
              {
                id: "p1",
                activeTabId: "ui-t2",
                tabs: [
                  { id: "ui-t2", kind: "terminal", title: "构建机", tabId: "term-2", closable: true },
                  { id: "f1", kind: "files", title: "nginx.conf", path: "/etc/nginx/nginx.conf", sessionId: "s1", closable: true },
                ],
              },
            ],
            activePaneId: "p1",
            closable: true,
          },
        ],
      });
    });
    mounted?.unmount();
    await show();

    const textarea = () => mounted!.container.querySelector<HTMLTextAreaElement>("textarea[aria-label='Message input']")!;
    setInputValue(textarea(), "@");
    click(
      [...mounted!.container.querySelectorAll("button")].find((button) =>
        button.textContent?.includes("构建机"),
      )!,
    );
    setInputValue(textarea(), "@");
    click(
      [...mounted!.container.querySelectorAll("button")].find((button) =>
        button.textContent?.includes("nginx.conf"),
      )!,
    );
    setInputValue(textarea(), "Inspect these two");
    click(mounted!.container.querySelector('button[title="Send (Enter)"]')!);
    await flush();

    const call = mocks.chat.mock.calls[0][0] as Record<string, unknown>;
    expect(call.refs).toEqual([
      expect.objectContaining({ kind: "tab", id: "term-2", label: expect.stringMatching(/^构建机 \(.+\)$/) as unknown, sessionId: undefined }),
      { kind: "file", id: "f1", label: "nginx.conf", path: "/etc/nginx/nginx.conf", sessionId: "s1" },
    ]);
    expect(call.message).toContain("[Reference]");
    expect(call.message).toContain("构建机");
  });

  it("offers a session approval that names its scope and syncs the decision", async () => {
    await sendAndEmit([
      {
        type: "confirmRequired",
        id: "call-round",
        tool: "exec_commands",
        rendered: "$ terraform plan",
        risk: "needs_confirm",
        commands: ["terraform plan"],
        sessionScope: "terraform command",
        confirmationNonce: "n-round",
      },
    ]);
    expect(mounted!.container.textContent).toContain("no more asking here: terraform command");
    clickButton(mounted!.container, "Allow for this conversation");
    await flush();
    expect(mocks.confirm.mock.calls[0][0].decision).toBe("allow_session");
    expect(mounted!.container.textContent).toContain("This type is allowed for this conversation");
  });

  it("shows policy and user refusals as interceptions instead of failures", async () => {
    await sendAndEmit([
      { type: "toolCall", id: "call-policy", name: "exec_commands", display: "rm -rf /data" },
      { type: "toolResult", id: "call-policy", ok: false, summary: "Denied by permission policy: Read-only permission mode forbids this operation", text: "Denied by permission policy: Read-only permission mode forbids this operation", exitCode: 1 },
      { type: "toolCall", id: "call-user", name: "write_file", display: "/etc/hosts" },
      { type: "toolResult", id: "call-user", ok: false, summary: "The user rejected this operation", text: "The user rejected this operation", exitCode: 1 },
      { type: "toolCall", id: "call-failed", name: "exec_commands", display: "false" },
      { type: "toolResult", id: "call-failed", ok: false, summary: "exit status 1", text: "exit status 1", exitCode: 1 },
    ]);
    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("Blocked");
    expect(text).toContain("Blocked because: Read-only permission mode forbids this operation");
    expect(text).toContain("This action was denied and not run.");
    expect(text).toContain("exit status 1");
    expect(text.match(/Blocked(?! because| by)/g)).toHaveLength(1);
    expect(text.split("Blocked because:").length - 1).toBe(1);
  });

  it("hides the session approval when the backend offers no scope", async () => {
    await sendAndEmit([
      {
        type: "confirmRequired",
        id: "call-danger",
        tool: "exec_commands",
        rendered: "$ kill -9 1",
        risk: "danger",
        reason: "Process termination",
        commands: ["kill -9 1"],
        confirmationNonce: "n-danger",
      },
    ]);
    const labels = [...mounted!.container.querySelectorAll("button")].map((button) => button.textContent);
    expect(labels).toContain("Allow once");
    expect(labels).not.toContain("Allow for this conversation");
    expect(labels).not.toContain("Always allow");
    expect(mounted!.container.textContent).toContain("High-risk action; needs your confirmation");
    expect(mounted!.container.textContent).toContain("Process termination");
  });

  it("uses structured commands for command interception rules and preview.path for file rules", async () => {
    act(() => useUi.setState({ aiRulePrefill: null }));
    await sendAndEmit([
      {
        type: "confirmRequired",
        id: "call-rule-command",
        tool: "exec_commands",
        rendered: "unexpected rendered",
        risk: "needs_confirm",
        commands: ["ls -l", "pwd"],
        confirmationNonce: "n-rule-command",
      },
    ]);
    clickButton(mounted!.container, "Always block");
    await flush();
    expect(useUi.getState().aiRulePrefill).toBe("ls -l\npwd");

    act(() => mocks.channels[0].onEvent({ type: "done", answer: "Done" }));
    await flush();
    mounted?.unmount();
    mocks.channels.length = 0;
    await show();
    act(() => useUi.setState({ aiRulePrefill: null }));
    await sendAndEmit([
      {
        type: "confirmRequired",
        id: "call-rule-file",
        tool: "write_file",
        rendered: "unexpected rendered",
        risk: "needs_confirm",
        preview: { path: "/etc/nginx/nginx.conf", before: "a", after: "b", kind: "edit" },
        confirmationNonce: "n-rule-file",
      },
    ]);
    clickButton(mounted!.container, "Always block");
    await flush();
    expect(useUi.getState().aiRulePrefill).toBe("/etc/nginx/nginx.conf");
  });

  it("hides interception-rule buttons for unsupported objects and shows an error with retry when permission loading fails", async () => {
    await sendAndEmit([
      {
        type: "confirmRequired",
        id: "call-unsupported",
        tool: "read_screen",
        rendered: "read_screen",
        confirmationNonce: "n-unsupported",
      },
    ]);
    expect([...mounted!.container.querySelectorAll("button")].some((b) => b.textContent === "Always block")).toBe(false);

    mocks.permissionState.mockRejectedValueOnce(new Error("Permission service unavailable"));
    click(mounted!.container.querySelector('button[title^="AI permissions"]')!);
    await flush();
    expect(mounted!.container.textContent).toContain("Could not read permission settings: Permission service unavailable");
    expect(mounted!.container.textContent).not.toContain("Reads run directly; changes need your confirmation.");

    mocks.permissionState.mockResolvedValue({ config: { mode: "read_write", dangerRules: [] }, globalMode: "read_write", hostResolved: false, source: "global" });
    clickButton(mounted!.container, "Retry");
    await flush();
    expect(mounted!.container.textContent).toContain("Reads run directly; changes need your confirmation.");
    expect(mounted!.container.textContent).not.toContain("formatting disks");
  });
});
