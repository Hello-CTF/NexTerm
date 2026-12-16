/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, deferred, flush, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  get: vi.fn(),
  set: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ipc/aiRunSettingsApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/aiRunSettingsApi")>()),
  aiRunSettingsApi: { get: mocks.get, set: mocks.set },
}));

import { AiRunSettingsCard } from "../../features/settings/AiRunSettingsCard";
import { useUi } from "../../app/store";
import { registerAccountPreferenceStore, type AccountPreferenceView } from "../../app/preferences";
import { flushMacrotask } from "./reactTestUtils";

let view: MountedView | null = null;

function advancedToggle(): HTMLButtonElement {
  const toggle = view!.container.querySelector<HTMLButtonElement>('button[data-advanced-toggle="ai-run-advanced"]');
  if (!toggle) throw new Error("AI run advanced settings toggle not found");
  return toggle;
}

// The step limit sits in the collapsed advanced panel; open it through its own toggle.
function input(): HTMLInputElement {
  if (advancedToggle().getAttribute("aria-expanded") === "false") click(advancedToggle());
  const element = view!.container.querySelector<HTMLInputElement>('input[aria-label="Maximum steps per answer"]');
  if (!element) throw new Error("step limit input not found");
  return element;
}

function saveButton(): HTMLButtonElement {
  const button = [...view!.container.querySelectorAll<HTMLButtonElement>("button")].find((candidate) => candidate.textContent?.trim() === "Save");
  if (!button) throw new Error("save button not found");
  return button;
}

beforeEach(() => {
  mocks.get.mockReset().mockResolvedValue({ maxTurns: 999, recordEvidence: true });
  mocks.set
    .mockReset()
    .mockImplementation(async (value: { maxTurns: number; recordEvidence?: boolean }) => ({ recordEvidence: true, ...value }));
  mocks.toast.mockReset();
  useUi.setState({ pushToast: mocks.toast });
});

afterEach(() => {
  view?.unmount();
  view = null;
  registerAccountPreferenceStore(null);
});

function evidenceSwitch(): HTMLInputElement {
  const element = view!.container.querySelector<HTMLInputElement>('input[aria-label="Record run evidence"]');
  if (!element) throw new Error("evidence switch not found");
  return element;
}

describe("AI run evidence setting", () => {
  it("starts on and saves the switch with the stored step limit", async () => {
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    expect(evidenceSwitch().checked).toBe(true);

    click(evidenceSwitch());
    await flush();

    expect(mocks.set).toHaveBeenCalledWith({ maxTurns: 999, recordEvidence: false });
    expect(evidenceSwitch().checked).toBe(false);
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.any(String));
  });

  it("moves the switch with the tap and puts it back when the save fails", async () => {
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    const pending = deferred<{ maxTurns: number; recordEvidence: boolean }>();
    mocks.set.mockReturnValue(pending.promise);

    click(evidenceSwitch());
    await flush();
    expect(evidenceSwitch().checked).toBe(false);

    pending.reject(new Error("offline"));
    await flush();
    expect(evidenceSwitch().checked).toBe(true);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("offline"));
  });

  it("keeps the switch off when loaded off and leaves it out of a step limit save", async () => {
    mocks.get.mockResolvedValue({ maxTurns: 999, recordEvidence: false });
    mocks.set.mockImplementation(async (value: { maxTurns: number }) => ({ recordEvidence: false, ...value }));
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    expect(evidenceSwitch().checked).toBe(false);

    setInputValue(input(), "50");
    click(saveButton());
    await flush();
    expect(mocks.set).toHaveBeenCalledWith({ maxTurns: 50 });
    expect(evidenceSwitch().checked).toBe(false);
  });
});

describe("AI step limit setting", () => {
  it("keeps the step limit in a collapsed advanced panel and the evidence switch visible", async () => {
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    expect(advancedToggle().getAttribute("aria-expanded")).toBe("false");
    expect(view.container.querySelector('input[aria-label="Maximum steps per answer"]')).toBeNull();
    expect(view.container.querySelector("[data-advanced-changed]")).toBeNull();
    expect(evidenceSwitch()).not.toBeNull();
    click(advancedToggle());
    expect(advancedToggle().getAttribute("aria-expanded")).toBe("true");
    expect(document.getElementById(advancedToggle().getAttribute("aria-controls")!)?.querySelector('[data-setting="ai-max-turns"]')).not.toBeNull();
  });

  it("marks the collapsed panel when the stored limit differs from the default", async () => {
    mocks.get.mockResolvedValue({ maxTurns: 40, recordEvidence: true });
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    const indicator = view.container.querySelector<HTMLElement>("[data-advanced-changed]");
    expect(indicator?.textContent).toContain("Changed settings: 1");
    expect(advancedToggle().getAttribute("aria-describedby")).toBe(indicator!.id);
  });

  it("loads the stored limit and saves a value in range", async () => {
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    expect(input().value).toBe("999");
    expect(saveButton().disabled).toBe(true);

    setInputValue(input(), "120");
    expect(saveButton().disabled).toBe(false);
    click(saveButton());
    await flush();

    expect(mocks.set).toHaveBeenCalledWith({ maxTurns: 120 });
    expect(input().value).toBe("120");
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.any(String));
  });

  it("does not save a value outside 1-999", async () => {
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    for (const value of ["0", "1000", "2.5", ""]) {
      setInputValue(input(), value);
      expect(saveButton().disabled).toBe(true);
    }
    expect(mocks.set).not.toHaveBeenCalled();
  });

  it("reports a load failure", async () => {
    mocks.get.mockRejectedValue(new Error("offline"));
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    expect(view.container.querySelector('[role="alert"]')?.textContent).toContain("offline");
    expect(input().disabled).toBe(true);
  });
});

describe("AI run settings sync", () => {
  function accountStore(overrides: Record<string, unknown>) {
    return {
      async getView(): Promise<AccountPreferenceView> {
        return { defaults: {}, overrides: { ...overrides } };
      },
      async putOverrides() {},
      async deleteOverrides() {},
    };
  }

  it("marks the card as synced with the account", async () => {
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    const badge = view.container.querySelector("#settings-ai-run .nx-card-title")?.parentElement?.querySelector("[data-sync-scope]");
    expect(badge?.getAttribute("data-sync-scope")).toBe("sync");
  });

  it("loads the settings again when a synced change arrives, keeping an unsaved edit", async () => {
    registerAccountPreferenceStore(accountStore({ "ai.maxTurns": 999 }));
    await flushMacrotask();
    view = mount(createElement(AiRunSettingsCard));
    await flush();
    expect(mocks.get).toHaveBeenCalledTimes(1);

    // Another device saved new values; the account view brings them.
    mocks.get.mockResolvedValue({ maxTurns: 40, recordEvidence: false });
    await act(async () => {
      registerAccountPreferenceStore(accountStore({ "ai.maxTurns": 40, "ai.recordEvidence": false }));
      await flushMacrotask();
    });
    await flush();
    expect(input().value).toBe("40");
    expect(evidenceSwitch().checked).toBe(false);

    // An unrelated preference change does not reload.
    const loads = mocks.get.mock.calls.length;
    await act(async () => {
      registerAccountPreferenceStore(accountStore({ "ai.maxTurns": 40, "ai.recordEvidence": false, "terminal.closeAction": "kill" }));
      await flushMacrotask();
    });
    await flush();
    expect(mocks.get).toHaveBeenCalledTimes(loads);

    setInputValue(input(), "77");
    mocks.get.mockResolvedValue({ maxTurns: 41, recordEvidence: false });
    await act(async () => {
      registerAccountPreferenceStore(accountStore({ "ai.maxTurns": 41, "ai.recordEvidence": false }));
      await flushMacrotask();
    });
    await flush();
    expect(input().value).toBe("77");
    expect(saveButton().disabled).toBe(false);
  });
});
