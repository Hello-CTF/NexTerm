/** @vitest-environment jsdom */
import { formatDateTime } from "../../i18n";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import {
  click,
  clickButton,
  deferred,
  flush,
  mount,
  setInputValue,
  chooseSelectOption,
  type MountedView,
} from "./reactTestUtils";
import { optionLabels, selectedLabel, selectTrigger } from "./selectProbe";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    list: vi.fn(),
    register: vi.fn(),
    setEnabled: vi.fn(),
    unregister: vi.fn(),
    modelOverview: vi.fn(),
    runs: vi.fn(),
    ask: vi.fn(),
    toast: vi.fn(),
    onClose: vi.fn(),
  };
});

vi.mock("../../ipc/cron", () => ({
  cronApi: {
    list: mocks.list,
    register: mocks.register,
    setEnabled: mocks.setEnabled,
    unregister: mocks.unregister,
  },
  cronTimeoutMs: (job: { timeout: number }) => Math.round(job.timeout / 1_000_000),
}));
vi.mock("../../ipc/commands", () => ({
  modelApi: { overview: mocks.modelOverview },
  aiApi: { runs: mocks.runs },
  dbApi: {},
  sessionApi: {},
  terminalApi: {},
  vaultApi: {},
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));

import { CronPanel } from "../../features/ai/CronPanel";
import { notifySyncedDataChanged } from "../../app/syncedRefresh";
import { useUi } from "../../app/store";

// English plural forms come from the en catalog, which the shared test setup does not load.

const CONV_ID = "c-1";

type TestJob = {
  id: string;
  sessionId: string;
  name?: string;
  prompt: string;
  schedule: string;
  timezone: string;
  enabled: boolean;
  timeout: number;
  modelProfileId?: string;
  createdAt: string;
  updatedAt: string;
  revision: number;
  nextRunAt: string;
  retryAt?: string;
  circuitOpenUntil?: string;
  consecutiveFailures?: number;
  lastError?: string;
  waitingForSync?: boolean;
  lease: { owner?: string };
  run: { id: string; scheduledFor: string; startedAt: string; deadline: string };
};

function job(overrides: Partial<TestJob> & { id: string; sessionId: string }): TestJob {
  return {
    prompt: "check disk",
    schedule: "0 2 * * *",
    timezone: "UTC",
    enabled: true,
    timeout: 60_000_000_000,
    createdAt: "2029-12-31T00:00:00Z",
    updatedAt: "2029-12-31T00:00:00Z",
    revision: 1,
    nextRunAt: "2030-01-01T02:00:00Z",
    lease: {},
    run: { id: "", scheduledFor: "", startedAt: "", deadline: "" },
    ...overrides,
  };
}

const JOB_A = job({ id: "j-1", sessionId: CONV_ID, name: "磁盘巡检" });

type TestProfile = {
  id: string;
  name: string;
  baseUrl: string;
  apiKey: string;
  model: string;
  temperature: number;
  contextWindow: number;
  proxy: string | null;
  stream: boolean;
};

function profile(overrides: Partial<TestProfile> & { id: string; name: string }): TestProfile {
  return {
    baseUrl: "https://api.example.com",
    apiKey: "sk-real-key",
    model: "example-model",
    temperature: 0.3,
    contextWindow: 32768,
    proxy: null,
    stream: true,
    ...overrides,
  };
}

const PROFILE_ACTIVE = profile({ id: "p-active", name: "生产档案" });
const PROFILE_OTHER = profile({ id: "p-other", name: "备用档案", model: "backup-model" });
const PROFILE_MASKED = profile({ id: "p-masked", name: "同步档案", apiKey: "********" });

const OVERVIEW = {
  profiles: [PROFILE_ACTIVE, PROFILE_OTHER, PROFILE_MASKED],
  activeId: "p-active",
};

function clickRowButton(container: ParentNode, rowText: string, buttonText: string): void {
  const button = [...container.querySelectorAll("button")].find(
    (candidate) =>
      candidate.textContent?.trim() === buttonText &&
      candidate.parentElement?.parentElement?.textContent?.includes(rowText),
  );
  if (!button) throw new Error(`Row button not found: ${rowText} / ${buttonText}`);
  click(button);
}

function mountPanel(conversationId = CONV_ID): MountedView {
  return mount(createElement(CronPanel, { conversationId, onClose: mocks.onClose }));
}

describe("CronPanel", () => {
  let mounted: MountedView | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    document.body.replaceChildren();
    useUi.setState({ pushToast: mocks.toast });
    mocks.list.mockResolvedValue([JOB_A]);
    mocks.modelOverview.mockResolvedValue(OVERVIEW);
    mocks.runs.mockResolvedValue([]);
    mocks.register.mockResolvedValue(job({ id: "j-new", sessionId: CONV_ID }));
    mocks.setEnabled.mockResolvedValue(undefined);
    mocks.unregister.mockResolvedValue(undefined);
  });
  afterEach(async () => {
    await flush();
    mounted?.unmount();
    mounted = undefined;
  });

  it("says that a model has to be chosen on this device before tasks can follow it", async () => {
    mocks.modelOverview.mockResolvedValue({ ...OVERVIEW, activeId: null });
    mounted = mount(createElement(CronPanel, { conversationId: CONV_ID, onClose: mocks.onClose }));
    await flush();
    await flush();
    expect(mounted.container.textContent).toContain("Tasks without a model of their own cannot run on this device until you choose one.");
    expect(mounted.container.textContent).toContain("Follow conversation (no model chosen on this device)");
    expect(mounted.container.querySelectorAll('[data-testid="choose-model"] li button')).toHaveLength(3);
  });

  it("reads and displays only the current conversation's scheduled jobs", async () => {
    mounted = mountPanel();
    expect(mounted.container.textContent).toContain("Reading…");
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Scheduled tasks");
    expect(text).toContain("磁盘巡检");
    expect(text).toContain("Pending");
    expect([...mounted.container.querySelectorAll(".nx-badge")].map((badge) => badge.textContent)).toContain("1 item");
    expect(mocks.list).toHaveBeenCalledTimes(1);
    expect(mocks.list).toHaveBeenCalledWith(CONV_ID);
  });

  it("says that a job waits for sync and what to check", async () => {
    mocks.list.mockResolvedValue([{ ...JOB_A, waitingForSync: true }]);
    mounted = mountPanel();
    await flush();
    const badges = [...mounted.container.querySelectorAll(".nx-badge")].map((badge) => badge.textContent);
    expect(badges).toContain("Waiting for sync");
    expect(mounted.container.textContent).toContain("unlock the credential vault if it is locked");
  });

  it("says why the server does not run the jobs of a closed account", async () => {
    mocks.list.mockResolvedValue([{ ...JOB_A, waitingForSync: true, closedReason: "Use the NexTerm app instead." }]);
    mounted = mountPanel();
    await flush();
    const badges = [...mounted.container.querySelectorAll(".nx-badge")].map((badge) => badge.textContent);
    expect(badges).toContain("Not running on the server");
    expect(badges).not.toContain("Waiting for sync");
    expect(mounted.container.textContent).toContain("Use the NexTerm app instead.");
  });

  it("shows the bound host name and unattended command guidance", async () => {
    mounted = mount(
      createElement(CronPanel, {
        conversationId: CONV_ID,
        hostName: "prod-host",
        onClose: mocks.onClose,
      }),
    );
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Host: prod-host");
    expect(text).toContain("no terminal is created");
    expect(text).toContain("have the AI run commands directly");
  });

  it("reloads jobs for the new conversation after switching conversations", async () => {
    const other = job({ id: "j-2", sessionId: "c-2", prompt: "backup db" });
    mocks.list.mockImplementation((sessionId: string) =>
      Promise.resolve(sessionId === CONV_ID ? [JOB_A] : [other]),
    );
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain("磁盘巡检");

    act(() => {
      mounted!.root.render(
        createElement(CronPanel, { conversationId: "c-2", onClose: mocks.onClose }),
      );
    });
    await flush();
    expect(mocks.list).toHaveBeenLastCalledWith("c-2");
    expect(mounted.container.textContent).toContain("backup db");
    expect(mounted.container.textContent).not.toContain("磁盘巡检");
  });

  it("shows the current conversation's empty-state hint when the list is empty", async () => {
    mocks.list.mockResolvedValue([]);
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain("This chat has no scheduled tasks yet.");
  });

  it("shows loading errors and allows retry", async () => {
    mocks.list.mockRejectedValueOnce(new Error("Storage failure")).mockResolvedValueOnce([JOB_A]);
    mounted = mountPanel();
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Could not read scheduled jobs: ");
    expect(text).toContain("Storage failure");

    clickButton(mounted.container, "Retry");
    await flush();
    expect(mounted.container.textContent).toContain("磁盘巡检");
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });

  it("keeps the refresh error instead of the stale list and recovers after retry", async () => {
    mocks.list.mockResolvedValueOnce([JOB_A]).mockRejectedValueOnce(new Error("Storage failure"));
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain("磁盘巡检");

    click(mounted.container.querySelector('button[title="Refresh"]')!);
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Storage failure");
    expect(text).not.toContain("磁盘巡检");

    clickButton(mounted.container, "Retry");
    await flush();
    expect(mounted.container.textContent).toContain("磁盘巡检");
  });

  it("discards late results from an older list request", async () => {
    const stale = deferred<TestJob[]>();
    mocks.list
      .mockReturnValueOnce(stale.promise)
      .mockResolvedValueOnce([JOB_A]);
    mounted = mountPanel();
    await flush();

    click(mounted.container.querySelector('button[title="Refresh"]')!);
    await flush();
    expect(mounted.container.textContent).toContain("磁盘巡检");

    stale.resolve([]);
    await flush();
    expect(mounted.container.textContent).toContain("磁盘巡检");
  });

  it("disables a job in the current conversation and updates it in place", async () => {
    mocks.setEnabled.mockResolvedValue({ ...JOB_A, enabled: false, revision: 2 });
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Disable");
    await flush();
    expect(mocks.setEnabled).toHaveBeenCalledWith(CONV_ID, "j-1", false);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Job disabled");
    expect(mounted.container.textContent).toContain("Disabled");
    expect(mocks.list).toHaveBeenCalledTimes(1);
  });

  it("reports enable/disable failures and reloads the list", async () => {
    mocks.setEnabled.mockRejectedValue(new Error("Storage failure"));
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Disable");
    await flush();
    expect(mocks.setEnabled).toHaveBeenCalledWith(CONV_ID, "j-1", false);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Failed to disable the task: "));
    expect(mocks.list).toHaveBeenCalledTimes(2);
    expect(mounted.container.textContent).toContain("磁盘巡检");
  });

  it("asks before deletion and does nothing when rejected", async () => {
    mocks.ask.mockResolvedValue(false);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Delete");
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    const question = String(mocks.ask.mock.calls[0]?.[0] ?? "");
    expect(question).toContain("磁盘巡检");
    expect(question).not.toMatch(/session|conversation/i);
    expect(mocks.unregister).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("磁盘巡检");
  });

  it("reloads after confirmed deletion and removes the job", async () => {
    mocks.ask.mockResolvedValue(true);
    let jobs: TestJob[] = [JOB_A];
    mocks.list.mockImplementation(() => Promise.resolve(jobs));
    mocks.unregister.mockImplementation(() => {
      jobs = [];
      return Promise.resolve(undefined);
    });
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Delete");
    await flush();
    expect(mocks.unregister).toHaveBeenCalledWith(CONV_ID, "j-1");
    expect(mocks.toast).toHaveBeenCalledWith("success", "Scheduled task deleted");
    expect(mounted.container.textContent).not.toContain("磁盘巡检");
    expect(mounted.container.textContent).toContain("This chat has no scheduled tasks yet.");
  });

  it("keeps the job and reports deletion failures", async () => {
    mocks.ask.mockResolvedValue(true);
    mocks.unregister.mockRejectedValue(new Error("Read-only database"));
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Delete");
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Failed to delete task: "));
    expect(mounted.container.textContent).toContain("磁盘巡检");
  });

  it("keeps unsaved text when a sync round reloads the list or the reload fails", async () => {
    mounted = mountPanel();
    await flush();
    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    await flush();
    const prompt = () => mounted!.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')!;
    setInputValue(prompt(), "my draft");
    for (const next of [() => Promise.resolve([]), () => Promise.reject(new Error("offline"))]) {
      mocks.list.mockImplementationOnce(next);
      const calls = mocks.list.mock.calls.length;
      act(() => notifySyncedDataChanged());
      await flush();
      expect(mocks.list).toHaveBeenCalledTimes(calls + 1);
      expect(prompt().value).toBe("my draft");
    }
  });

  it("omits the conversation selector from the create form and uses the current conversation automatically", async () => {
    mounted = mountPanel();
    await flush();

    clickButton(mounted.container, "New scheduled task");
    expect(mounted.container.querySelector('select[aria-label*="conversation" i]')).toBeNull();
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[aria-label="Job name"]')!,
      "Clean logs",
    );
    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')!,
      "truncate old logs",
    );
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[aria-label="Cron expression"]')!,
      "0 4 * * *",
    );
    clickButton(mounted.container, "Advanced settings");
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>(
        'input[aria-label="Timeout per run (sec)"]',
      )!,
      "120",
    );
    clickButton(mounted.container, "Create");
    await flush();

    expect(mocks.register).toHaveBeenCalledWith({
      sessionId: CONV_ID,
      name: "Clean logs",
      prompt: "truncate old logs",
      schedule: "0 4 * * *",
      timezone: "UTC",
      timeoutMs: 120_000,
    });
    expect(mocks.toast).toHaveBeenCalledWith("success", "Scheduled task created");
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });

  it("collapses advanced settings by default for create and for edits with non-default timezone or timeout until expanded manually", async () => {
    mounted = mountPanel();
    await flush();

    clickButton(mounted.container, "New scheduled task");
    expect(mounted.container.querySelector('input[aria-label="Time zone"]')).toBeNull();
    expect(mounted.container.querySelector('input[aria-label="Timeout per run (sec)"]')).toBeNull();
    clickButton(mounted.container, "Advanced settings");
    expect(mounted.container.querySelector('input[aria-label="Time zone"]')).not.toBeNull();
    clickButton(mounted.container, "Cancel");

    const custom = job({
      id: "j-3",
      sessionId: CONV_ID,
      name: "Custom timezone",
      timezone: "Asia/Shanghai",
      timeout: 0,
    });
    mocks.list.mockResolvedValue([custom]);
    click(mounted.container.querySelector('button[title="Refresh"]')!);
    await flush();

    clickRowButton(mounted.container, "Custom timezone", "Edit");
    expect(mounted.container.querySelector('input[aria-label="Time zone"]')).toBeNull();

    clickButton(mounted.container, "Advanced settings");
    const tz = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Time zone"]');
    expect(tz?.value).toBe("Asia/Shanghai");
  });

  it("does not auto-expand advanced settings when editing a job whose empty timezone is equivalent to UTC", async () => {
    const emptyTz = job({
      id: "j-4",
      sessionId: CONV_ID,
      name: "Empty timezone job",
      timezone: "",
      timeout: 0,
    });
    mocks.list.mockResolvedValue([emptyTz]);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "Empty timezone job", "Edit");
    expect(mounted.container.querySelector('input[aria-label="Time zone"]')).toBeNull();
    expect(mounted.container.querySelector('input[aria-label="Timeout per run (sec)"]')).toBeNull();
  });

  it("shows the backend rejection reason and preserves the form when creation fails", async () => {
    mocks.register.mockRejectedValue({
      code: "bad_param",
      message: "invalid cron schedule",
    });
    mounted = mountPanel();
    await flush();

    clickButton(mounted.container, "New scheduled task");
    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')!,
      "do something",
    );
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[aria-label="Cron expression"]')!,
      "not a cron",
    );
    clickButton(mounted.container, "Create");
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("The input is not valid. Check it and try again.");
    expect(mounted.container.querySelector('textarea[aria-label="Job prompt"]')).not.toBeNull();
    expect(mocks.list).toHaveBeenCalledTimes(1);
  });

  it("uses a full-width colon and shows the pending execution time on task cards", async () => {
    const noNext = job({ id: "j-3", sessionId: CONV_ID, nextRunAt: "" });
    mocks.list.mockResolvedValue([noNext]);
    mounted = mountPanel();
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("No upcoming run time");
    expect(text).not.toContain("reconcil");
  });

  it("points the model profile default at the active profile, lists every profile, and never exposes keys", async () => {
    mounted = mountPanel();
    await flush();
    clickButton(mounted.container, "New scheduled task");
    expect(selectedLabel(mounted.container, "Model profile")).toContain("Follow conversation (current: 生产档案)");
    const labels = optionLabels(mounted.container, "Model profile");
    expect(labels[0]).toContain("Follow conversation (current: 生产档案)");
    expect(labels.some((l) => l.includes("生产档案 · example-model"))).toBe(true);
    expect(labels.some((l) => l.includes("备用档案 · backup-model"))).toBe(true);
    expect(labels.some((l) => l.includes("同步档案 · example-model (key saved)"))).toBe(true);
    expect(labels.join("\n")).not.toContain("sk-real-key");
    expect(mocks.modelOverview).toHaveBeenCalled();
  });

  it("persists the selected model profile with a newly created job", async () => {
    mocks.register.mockResolvedValue(job({ id: "j-9", sessionId: CONV_ID }));
    mounted = mountPanel();
    await flush();

    clickButton(mounted.container, "New scheduled task");
    chooseSelectOption(mounted.container, "Model profile", "备用档案");
    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')!,
      "truncate old logs",
    );
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[aria-label="Cron expression"]')!,
      "0 4 * * *",
    );
    clickButton(mounted.container, "Create");
    await flush();

    expect(mocks.register).toHaveBeenCalledWith({
      sessionId: CONV_ID,
      prompt: "truncate old logs",
      schedule: "0 4 * * *",
      timezone: "UTC",
      modelProfileId: "p-other",
    });
    expect(mocks.toast).toHaveBeenCalledWith("success", "Scheduled task created");
  });

  it("prefills current values, discloses replacement semantics, creates a disabled replacement, deletes the old job, and restores the original enabled state", async () => {
    const withProfile = job({
      id: "j-1",
      sessionId: CONV_ID,
      name: "磁盘巡检",
      modelProfileId: "p-other",
    });
    mocks.list.mockResolvedValue([withProfile]);
    mocks.register.mockResolvedValue(
      job({ id: "j-10", sessionId: CONV_ID, modelProfileId: "p-active", enabled: false }),
    );
    mocks.setEnabled.mockResolvedValue(
      job({ id: "j-10", sessionId: CONV_ID, modelProfileId: "p-active", enabled: true }),
    );
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Edit scheduled task");
    expect(text).toContain("past run records are not kept");

    expect(selectedLabel(mounted.container, "Model profile")).toContain("备用档案 · backup-model");
    chooseSelectOption(mounted.container, "Model profile", "生产档案 · example-model");
    clickButton(mounted.container, "Save");
    await flush();

    expect(mocks.register).toHaveBeenCalledWith({
      sessionId: CONV_ID,
      name: "磁盘巡检",
      prompt: "check disk",
      schedule: "0 2 * * *",
      timezone: "UTC",
      timeoutMs: 60_000,
      modelProfileId: "p-active",
      disabled: true,
    });
    expect(mocks.unregister).toHaveBeenCalledWith(CONV_ID, "j-1");
    expect(mocks.setEnabled).toHaveBeenCalledWith(CONV_ID, "j-10", true);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Scheduled task updated");
  });

  it("keeps a disabled job disabled while editing it", async () => {
    const disabledJob = job({ id: "j-2", sessionId: CONV_ID, enabled: false });
    mocks.list.mockResolvedValue([disabledJob]);
    mocks.register.mockResolvedValue(job({ id: "j-11", sessionId: CONV_ID, enabled: false }));
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "check disk", "Edit");
    clickButton(mounted.container, "Save");
    await flush();

    expect(mocks.register).toHaveBeenCalledWith({
      sessionId: CONV_ID,
      prompt: "check disk",
      schedule: "0 2 * * *",
      timezone: "UTC",
      timeoutMs: 60_000,
      disabled: true,
    });
    expect(mocks.unregister).toHaveBeenCalledWith(CONV_ID, "j-2");
    expect(mocks.setEnabled).not.toHaveBeenCalled();
  });

  it("rolls back the new job when deleting the old job fails, such as when it starts running during save, without leaving duplicates", async () => {
    mocks.register.mockResolvedValue(job({ id: "j-10", sessionId: CONV_ID, enabled: false }));
    mocks.unregister
      .mockRejectedValueOnce(new Error("The task is running and cannot be deleted"))
      .mockResolvedValueOnce(undefined);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    clickButton(mounted.container, "Save");
    await flush();

    expect(mocks.register).toHaveBeenCalledTimes(1);
    expect(mocks.register).toHaveBeenCalledWith(expect.objectContaining({ disabled: true }));
    expect(mocks.unregister).toHaveBeenNthCalledWith(1, CONV_ID, "j-1");
    expect(mocks.unregister).toHaveBeenNthCalledWith(2, CONV_ID, "j-10");
    expect(mocks.setEnabled).not.toHaveBeenCalled();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("could not delete the original task");
    expect(text).toContain("The original is unchanged.");
    expect(text).toContain("The task is running and cannot be deleted");
    expect(mounted.container.querySelector('textarea[aria-label="Job prompt"]')).not.toBeNull();
    expect(mocks.toast).not.toHaveBeenCalledWith("success", "Scheduled task updated");
  });

  it("keeps a persistent manual-resolution warning when rollback also fails, disables editing for affected jobs, and clears it after resolution", async () => {
    mocks.register.mockResolvedValue(job({ id: "j-10", sessionId: CONV_ID, enabled: false }));
    mocks.unregister.mockRejectedValue(new Error("Storage failure"));
    const both = [JOB_A, job({ id: "j-10", sessionId: CONV_ID, enabled: false })];
    mocks.list.mockResolvedValue(both);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    clickButton(mounted.container, "Save");
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("delete one manually");
    expect(text).toContain(`${CONV_ID}/j-1`);
    expect(text).toContain(`${CONV_ID}/j-10`);
    expect(text).toContain("Storage failure");
    const editDisabledFor = (rowText: string) =>
      [...mounted!.container.querySelectorAll("button")].find(
        (b) =>
          b.textContent?.trim() === "Edit" &&
          b.parentElement?.parentElement?.textContent?.includes(rowText),
      )?.disabled;
    expect(editDisabledFor("磁盘巡检")).toBe(true);
    expect(editDisabledFor("check disk")).toBe(true);

    mocks.list.mockResolvedValue([JOB_A]);
    click(mounted.container.querySelector('button[title="Refresh"]')!);
    await flush();
    expect(mounted.container.textContent).not.toContain("delete one manually");
  });

  it("does not treat a read failure as conflict resolution and keeps the warning", async () => {
    mocks.register.mockResolvedValue(job({ id: "j-10", sessionId: CONV_ID, enabled: false }));
    mocks.unregister.mockRejectedValue(new Error("Storage failure"));
    const both = [JOB_A, job({ id: "j-10", sessionId: CONV_ID, enabled: false })];
    mocks.list.mockResolvedValue(both);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    clickButton(mounted.container, "Save");
    await flush();
    expect(mounted.container.textContent).toContain("delete one manually");

    mocks.list.mockRejectedValue(new Error("Disk exploded"));
    click(mounted.container.querySelector('button[title="Refresh"]')!);
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Disk exploded");
    expect(text).toContain("delete one manually");

    mocks.list.mockResolvedValue(both);
    click(mounted.container.querySelector('button[title="Refresh"]')!);
    await flush();
    expect(mounted.container.textContent).toContain("delete one manually");

    mocks.list.mockResolvedValue([JOB_A]);
    click(mounted.container.querySelector('button[title="Refresh"]')!);
    await flush();
    expect(mounted.container.textContent).not.toContain("delete one manually");
  });

  it("blocks saving while the row enable/disable action is pending and submits the latest state after it completes", async () => {
    const slowToggle = deferred<TestJob>();
    mocks.setEnabled.mockReturnValue(slowToggle.promise);
    mocks.register.mockResolvedValue(job({ id: "j-10", sessionId: CONV_ID, enabled: false }));
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    clickRowButton(mounted.container, "磁盘巡检", "Disable");
    await flush();

    const save = [...mounted.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Save",
    );
    expect(save?.disabled).toBe(true);
    expect(save?.getAttribute("title")).toBe("This task is being enabled or disabled. Save after it finishes.");
    if (save) click(save);
    await flush();
    expect(mocks.register).not.toHaveBeenCalled();

    slowToggle.resolve(job({ id: "j-1", sessionId: CONV_ID, name: "磁盘巡检", enabled: false }));
    await flush();
    const saveAfter = [...mounted.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Save",
    );
    expect(saveAfter?.disabled).toBe(false);
    clickButton(mounted.container, "Save");
    await flush();

    expect(mocks.register).toHaveBeenCalledWith(expect.objectContaining({ disabled: true }));
    expect(mocks.unregister).toHaveBeenCalledWith(CONV_ID, "j-1");
    expect(mocks.setEnabled).not.toHaveBeenCalledWith(CONV_ID, "j-10", true);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Scheduled task updated");
  });

  it("keeps the replacement disabled and reports the error when enabling it fails", async () => {
    mocks.register.mockResolvedValue(job({ id: "j-10", sessionId: CONV_ID, enabled: false }));
    mocks.setEnabled.mockRejectedValue(new Error("Storage failure"));
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    clickButton(mounted.container, "Save");
    await flush();

    expect(mocks.setEnabled).toHaveBeenCalledWith(CONV_ID, "j-10", true);
    expect(mocks.toast).toHaveBeenCalledWith(
      "error",
      expect.stringContaining("Task saved but could not be enabled: Storage failure"),
    );
    expect(mounted.container.querySelector('textarea[aria-label="Job prompt"]')).toBeNull();
  });

  it("locks enable/disable, delete, and edit actions for a row while saving", async () => {
    const slow = deferred<TestJob>();
    mocks.register.mockReturnValue(slow.promise);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    clickButton(mounted.container, "Save");
    await flush();

    const rowButton = (label: string) =>
      [...mounted!.container.querySelectorAll("button")].find(
        (b) =>
          b.textContent?.trim() === label &&
          b.parentElement?.parentElement?.textContent?.includes("磁盘巡检"),
      );
    expect(rowButton("Disable")?.disabled).toBe(true);
    expect(rowButton("Delete")?.disabled).toBe(true);
    expect(rowButton("Edit")?.disabled).toBe(true);

    slow.resolve(job({ id: "j-10", sessionId: CONV_ID }));
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith("success", "Scheduled task updated");
  });

  it("blocks deletion and repeated editing while an edit is open but still allows enable/disable", async () => {
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    const rowButton = (label: string) =>
      [...mounted!.container.querySelectorAll("button")].find(
        (b) =>
          b.textContent?.trim() === label &&
          b.parentElement?.parentElement?.textContent?.includes("磁盘巡检"),
      );
    expect(rowButton("Delete")?.disabled).toBe(true);
    expect(rowButton("Delete")?.getAttribute("title")).toBe("Editing. Save or cancel first.");
    expect(rowButton("Edit")?.disabled).toBe(true);
    expect(rowButton("Disable")?.disabled).toBe(false);
  });

  it("does not allow editing a running job", async () => {
    const running = job({
      id: "j-1",
      sessionId: CONV_ID,
      name: "磁盘巡检",
      run: { id: "r-1", scheduledFor: "", startedAt: "", deadline: "" },
    });
    mocks.list.mockResolvedValue([running]);
    mounted = mountPanel();
    await flush();

    const edit = [...mounted.container.querySelectorAll("button")].find(
      (b) =>
        b.textContent?.trim() === "Edit" &&
        b.parentElement?.parentElement?.textContent?.includes("磁盘巡检"),
    );
    expect(edit?.disabled).toBe(true);
    expect(edit?.getAttribute("title")).toBe("The job is running and cannot be edited right now");
  });

  it("shows that a job without an assigned profile follows the current profile", async () => {
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain("Follow conversation (current: 生产档案)");
  });

  it("marks a deleted saved profile and offers an unknown-profile option and warning while editing", async () => {
    const orphan = job({
      id: "j-1",
      sessionId: CONV_ID,
      name: "磁盘巡检",
      modelProfileId: "p-ghost",
    });
    mocks.list.mockResolvedValue([orphan]);
    mounted = mountPanel();
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Profile deleted");
    expect(text).toContain("p-ghost");

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    expect(mounted.container.textContent).toContain("The task's model was deleted");
    expect(selectedLabel(mounted.container, "Model profile")).toContain("p-ghost");
    const labels = optionLabels(mounted.container, "Model profile");
    expect(labels.some((l) => l.includes("Unknown profile (may have been deleted)") && l.includes("p-ghost"))).toBe(
      true,
    );
  });

  it("reports profile-loading failures without affecting the job list or creation", async () => {
    mocks.modelOverview.mockRejectedValue(new Error("Profile service unavailable"));
    const withProfile = job({
      id: "j-1",
      sessionId: CONV_ID,
      name: "磁盘巡检",
      modelProfileId: "p-other",
    });
    mocks.list.mockResolvedValue([withProfile]);
    mocks.register.mockResolvedValue(job({ id: "j-9", sessionId: CONV_ID }));
    mounted = mountPanel();
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("磁盘巡检");
    expect(text).toContain("Profile p-other");
    expect(text).not.toContain("Profile deleted");

    clickButton(mounted.container, "New scheduled task");
    expect(mounted.container.textContent).toContain("Could not read the model list: Profile service unavailable");
    expect(optionLabels(mounted.container, "Model profile")).toEqual(["Follow conversation (could not be read)"]);

    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')!,
      "do something",
    );
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[aria-label="Cron expression"]')!,
      "0 1 * * *",
    );
    clickButton(mounted.container, "Create");
    await flush();
    expect(mocks.register).toHaveBeenCalledWith({
      sessionId: CONV_ID,
      prompt: "do something",
      schedule: "0 1 * * *",
      timezone: "UTC",
    });
  });

  it("shows unknown profile status in the edit form when profile loading fails instead of claiming deletion", async () => {
    mocks.modelOverview.mockRejectedValue(new Error("Profile service unavailable"));
    const withProfile = job({
      id: "j-1",
      sessionId: CONV_ID,
      name: "磁盘巡检",
      modelProfileId: "p-other",
    });
    mocks.list.mockResolvedValue([withProfile]);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Could not read the model list: Profile service unavailable");
    expect(text).toContain("Cannot confirm the task's model");
    expect(text).not.toContain("may have been deleted");
    expect(text).not.toContain("was deleted");
    expect(selectedLabel(mounted.container, "Model profile")).toContain("p-other");
    const labels = optionLabels(mounted.container, "Model profile");
    expect(labels[0]).toContain("Follow conversation (could not be read)");
    expect(
      labels.some((l) => l.includes("Saved profile (could not be read)") && l.includes("p-other")),
    ).toBe(true);
  });

  it("shows the loading state in the profile default option and updates it after loading completes", async () => {
    const slow = deferred<typeof OVERVIEW>();
    mocks.modelOverview.mockReturnValue(slow.promise);
    mounted = mountPanel();
    await flush();

    clickButton(mounted.container, "New scheduled task");
    expect(optionLabels(mounted.container, "Model profile")[0]).toContain("Follow conversation (reading…)");

    slow.resolve(OVERVIEW);
    await flush();
    expect(optionLabels(mounted.container, "Model profile")[0]).toContain("Follow conversation (current: 生产档案)");
  });

  it("rejects creation and reports it when the selected profile is found to be deleted before submission", async () => {
    mounted = mountPanel();
    await flush();

    clickButton(mounted.container, "New scheduled task");
    chooseSelectOption(mounted.container, "Model profile", "备用档案");
    mocks.modelOverview.mockResolvedValue({ profiles: [PROFILE_ACTIVE], activeId: "p-active" });
    act(() => useUi.getState().bumpModelProfilesRevision());
    await flush();

    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')!,
      "do something",
    );
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[aria-label="Cron expression"]')!,
      "0 1 * * *",
    );
    clickButton(mounted.container, "Create");
    await flush();

    expect(mocks.register).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("The selected model was deleted");
  });

  it("shows the model of the conversation's latest run as the followed model", async () => {
    mocks.runs.mockResolvedValue([{ id: "r-1", profileId: "p-other" }]);
    mounted = mountPanel();
    await flush();
    expect(mocks.runs).toHaveBeenCalledWith(CONV_ID, 20);
    expect(mounted.container.textContent).toContain("Follow conversation (current: 备用档案)");
    clickButton(mounted.container, "New scheduled task");
    expect(selectedLabel(mounted.container, "Model profile")).toContain("Follow conversation (current: 备用档案)");
  });

  it("ignores a later subagent run when resolving the followed model", async () => {
    mocks.runs.mockResolvedValue([
      { id: "r-2", source: "subagent", profileId: "p-active" },
      { id: "r-1", source: "chat", profileId: "p-other" },
    ]);
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain("Follow conversation (current: 备用档案)");
  });

  it("falls back to the active profile when the latest run's profile no longer exists", async () => {
    mocks.runs.mockResolvedValue([{ id: "r-1", profileId: "p-deleted" }]);
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain("Follow conversation (current: 生产档案)");
  });

  it("refreshes profile data after the profile revision increments", async () => {
    mocks.modelOverview.mockResolvedValue({ profiles: [], activeId: null });
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain("Follow conversation");

    mocks.modelOverview.mockResolvedValue(OVERVIEW);
    mocks.runs.mockResolvedValue([]);
    act(() => useUi.getState().bumpModelProfilesRevision());
    await flush();
    expect(mounted.container.textContent).toContain("Follow conversation (current: 生产档案)");
    expect(mocks.modelOverview).toHaveBeenCalledTimes(2);
  });

  it("wraps long job names without overflowing narrow screens and allows the model profile row to wrap", async () => {
    const longName = job({
      id: "j-1",
      sessionId: CONV_ID,
      name: "r120-intentionally-long-disk-inspection-job-name-for-narrow-screen-wrapping",
    });
    mocks.list.mockResolvedValue([longName]);
    mounted = mountPanel();
    await flush();

    const nameSpan = [...mounted.container.querySelectorAll("span")].find(
      (s) => s.textContent === longName.name,
    );
    expect(nameSpan).toBeTruthy();
    expect(nameSpan!.className).toContain("break-words");

    clickButton(mounted.container, "New scheduled task");
    const root = selectTrigger(mounted.container, "Model profile").closest(".nx-select-root") as HTMLElement;
    expect(root).toBeTruthy();
    const row = root.parentElement!;
    expect(row.className).toContain("flex-wrap");
    expect(root.className).toContain("min-w-0");
    expect(root.className).toContain("flex-1");
    expect(selectedLabel(mounted.container, "Model profile")).toContain("Follow conversation");
  });

  it("uses the latest of schedule, retry, and circuit-breaker times for next execution and prioritizes disabled state without showing pending execution", async () => {
    const scheduled = job({
      id: "j-scheduled",
      sessionId: CONV_ID,
      name: "Latest time",
      nextRunAt: "2030-01-01T02:00:00Z",
      retryAt: "2031-02-03T04:00:00Z",
      circuitOpenUntil: "2032-04-05T06:00:00Z",
    });
    mocks.list.mockResolvedValue([scheduled]);
    mounted = mountPanel();
    await flush();
    expect(mounted.container.textContent).toContain(
      `Next run ${formatDateTime(Date.parse("2032-04-05T06:00:00Z"), { dateStyle: "medium", timeStyle: "medium" })}`,
    );
    expect(mounted.container.textContent).toContain("Enabling, disabling and deleting affect only the selected task.");
    expect(mounted.container.textContent).toContain("Deleting a conversation also deletes its scheduled tasks.");

    const disabled = job({
      id: "j-disabled",
      sessionId: CONV_ID,
      name: "Disabled job",
      enabled: false,
      nextRunAt: "2030-01-01T02:00:00Z",
      retryAt: "2031-02-03T04:00:00Z",
      circuitOpenUntil: "2032-04-05T06:00:00Z",
      run: { id: "running-1", scheduledFor: "", startedAt: "", deadline: "" },
    });
    mocks.list.mockResolvedValue([disabled]);
    mounted.unmount();
    mounted = mountPanel();
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Disabled");
    expect(text).toContain("No upcoming run time");
    const badges = [...mounted.container.querySelectorAll(".nx-badge")].map((badge) => badge.textContent);
    expect(badges).not.toContain("Running");
    expect(badges).not.toContain("Paused");
    expect(text).not.toContain("Next run");
  });

  it("requires confirmation for unsaved edits before switching jobs, canceling, or closing the panel", async () => {
    const other = job({ id: "j-other", sessionId: CONV_ID, name: "Backup job", prompt: "backup" });
    mocks.list.mockResolvedValue([JOB_A, other]);
    mocks.ask.mockResolvedValue(false);
    mounted = mountPanel();
    await flush();

    clickRowButton(mounted.container, "磁盘巡检", "Edit");
    setInputValue(
      mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')!,
      "dirty draft",
    );
    clickRowButton(mounted.container, "Backup job", "Edit");
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')?.value).toBe("dirty draft");

    click(mounted.container.querySelector('button[title="Close"]')!);
    await flush();
    expect(mocks.onClose).not.toHaveBeenCalled();

    clickButton(mounted.container, "Cancel");
    await flush();
    expect(mounted.container.querySelector('textarea[aria-label="Job prompt"]')).not.toBeNull();

    mocks.ask.mockResolvedValue(true);
    clickRowButton(mounted.container, "Backup job", "Edit");
    await flush();
    expect(mounted.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Job prompt"]')?.value).toBe("backup");

    click(mounted.container.querySelector('button[title="Close"]')!);
    await flush();
    expect(mocks.onClose).toHaveBeenCalledTimes(1);
  });
});
