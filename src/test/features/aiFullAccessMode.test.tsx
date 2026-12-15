/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, flushUntil, mount, type MountedView } from "./reactTestUtils";
import type { AiPermissionMode, AiPermissionState } from "../../ipc/commands";
import type { AiChatCtx } from "../../features/ai/panel/aiChatCtx";

const mocks = vi.hoisted(() => ({ ask: vi.fn() }));

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});

vi.mock("../../features/ai/GrantPanel", () => ({ GrantPanel: () => null }));

import { AiChatPanels } from "../../features/ai/panel/AiChatPanels";

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function stateOf(globalMode: AiPermissionMode, hostMode?: AiPermissionMode, hostResolved = true): AiPermissionState {
  return {
    config: { mode: hostMode ?? globalMode, dangerRules: [] },
    globalMode,
    hostMode,
    hostResolved,
    source: hostMode ? "host" : "global",
  };
}

function renderPanels(permState: AiPermissionState, permScope?: Record<string, unknown>, production = false) {
  const switchMode = vi.fn();
  const setHostOverride = vi.fn();
  const ctx = {
    permOpen: true,
    setPermOpen: vi.fn(),
    permError: null,
    loadPermission: vi.fn(),
    perm: permState.config,
    permState,
    permScope,
    switchMode,
    setHostOverride,
    planMode: false,
    setPlanMode: vi.fn(),
    aiScopeAssetId: undefined,
    aiScopeProduction: production ? { production: true, environment: "Production" } : null,
    tasksOpen: false,
  } as unknown as AiChatCtx;
  mounted = mount(createElement(AiChatPanels, { ctx }));
  return { switchMode, setHostOverride };
}

function modeButton(label: string): HTMLButtonElement {
  const group = document.querySelector('[role="radiogroup"][aria-label="AI permission mode"]');
  const button = [...(group?.querySelectorAll<HTMLButtonElement>('[role="radio"]') ?? [])].find((item) => item.textContent === label);
  if (!button) throw new Error(`mode button ${label} not found`);
  return button;
}

function hostSwitch(): HTMLButtonElement | null {
  return [...document.querySelectorAll<HTMLButtonElement>('button[role="switch"]')].find((item) =>
    item.textContent?.includes("Separate setting for this host"),
  ) ?? null;
}

const scope = { sessionId: "session-1", tabId: "tab-1" };

describe("AI permission panel", () => {
  it("asks before switching to full access and keeps the previous mode when cancelled", async () => {
    mocks.ask.mockResolvedValue(false);
    const { switchMode } = renderPanels(stateOf("read_write"), scope);
    click(modeButton("Full access"));
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    await Promise.resolve();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    const [message, options] = mocks.ask.mock.calls[0] as [string, { title?: string; kind?: string }];
    expect(message).toContain("Full access");
    expect(message).toContain("high-risk");
    // Without a host override the switch applies to every host, even when the panel is opened on a terminal.
    expect(message).toContain("On every host without its own mode");
    expect(options).toMatchObject({ kind: "warning" });
    expect(switchMode).not.toHaveBeenCalled();
    expect(modeButton("Read-write").getAttribute("aria-checked")).toBe("true");
  });

  it("names the current host when it has its own mode", async () => {
    mocks.ask.mockResolvedValue(true);
    const { switchMode } = renderPanels(stateOf("read_write", "silent"), scope);
    click(modeButton("Full access"));
    await flushUntil(() => switchMode.mock.calls.length > 0);
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("On this host");
    expect(switchMode).toHaveBeenCalledWith("full_access");
  });

  it("does not ask for the other modes", async () => {
    const { switchMode } = renderPanels(stateOf("full_access"));
    expect(document.body.textContent).toContain("block-rule hits and changes across hosts still ask");
    click(modeButton("Auto run"));
    await flushUntil(() => switchMode.mock.calls.length > 0);
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(switchMode).toHaveBeenCalledWith("silent");
  });

  it("labels the global mode and offers an explicit host override without a separate global button", async () => {
    const { setHostOverride, switchMode } = renderPanels(stateOf("silent"), scope);
    expect(document.body.textContent).toContain("Global mode");
    expect(document.body.textContent).toContain("All hosts");
    expect([...document.querySelectorAll("button")].some((item) => item.textContent === "Set as global default")).toBe(false);
    const toggle = hostSwitch();
    expect(toggle?.getAttribute("aria-checked")).toBe("false");
    click(toggle!);
    await flushUntil(() => setHostOverride.mock.calls.length > 0);
    expect(setHostOverride).toHaveBeenCalledWith(true);
    expect(switchMode).not.toHaveBeenCalled();
  });

  it("shows an explicit host override with the global mode it hides", async () => {
    const { setHostOverride } = renderPanels(stateOf("read_write", "read_only"), scope);
    expect(document.body.textContent).toContain("This host's mode");
    expect(document.body.textContent).toContain("This host only");
    const toggle = hostSwitch();
    expect(toggle?.getAttribute("aria-checked")).toBe("true");
    expect(toggle?.textContent).toContain("global mode is “Read-write”");
    expect(modeButton("Read-only").getAttribute("aria-checked")).toBe("true");
    click(toggle!);
    await flushUntil(() => setHostOverride.mock.calls.length > 0);
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(setHostOverride).toHaveBeenCalledWith(false);
  });

  it("asks before a host follows a global full access", async () => {
    mocks.ask.mockResolvedValue(false);
    const { setHostOverride } = renderPanels(stateOf("full_access", "read_write"), scope);
    click(hostSwitch()!);
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    await Promise.resolve();
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("On this host");
    expect(setHostOverride).not.toHaveBeenCalled();
  });

  it("offers no host override without a terminal host", () => {
    renderPanels(stateOf("read_write"));
    expect(hostSwitch()).toBeNull();
    mounted?.unmount();
    renderPanels(stateOf("read_write", undefined, false), scope);
    expect(hostSwitch()).toBeNull();
  });

  it("explains that full access is decided as Auto run on a production host", () => {
    renderPanels(stateOf("full_access"), scope, true);
    expect(document.body.textContent).toContain("Full access is treated as Auto run here");
  });
});
