/** @vitest-environment jsdom */
// Synced scheduled jobs bound to other devices are listed read-only with their device and can be removed everywhere.
import { afterEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, flush, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  cronForeignList: vi.fn(),
  cronForeignRemove: vi.fn(),
  cronForeignAdopt: vi.fn(),
  ask: vi.fn(),
  assetList: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  assetApi: { list: mocks.assetList },
  syncApi: { cronForeignList: mocks.cronForeignList, cronForeignRemove: mocks.cronForeignRemove, cronForeignAdopt: mocks.cronForeignAdopt },
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));

import { ForeignCronSection } from "../../features/settings/syncForeignCron";

let mounted: MountedView | undefined;

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.clearAllMocks();
});

function button(label: string): HTMLButtonElement {
  return [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === label)!;
}
const removeButton = () => button("Delete");

const JOB = { id: "job-1", name: "disk report", prompt: "report disk usage", schedule: "0 9 * * *", timezone: "UTC", enabled: true, deviceId: "dev-a", deviceName: "laptop" };

describe("ForeignCronSection", () => {
  it("shows jobs of other devices with the device that runs them and removes one after confirmation", async () => {
    mocks.cronForeignList.mockResolvedValueOnce([JOB]).mockResolvedValueOnce([]);
    mocks.cronForeignRemove.mockResolvedValue(undefined);
    mocks.ask.mockResolvedValue(true);
    mounted = mount(createElement(ForeignCronSection));
    await flush();
    expect(mounted.container.textContent).toContain("disk report");
    expect(mounted.container.textContent).toContain("runs on laptop");

    click(removeButton());
    await flush();
    await flush();
    expect(mocks.cronForeignRemove).toHaveBeenCalledWith("job-1");
    expect(mounted.container.textContent).not.toContain("disk report");
  });

  it("adopts a job to this device after confirmation", async () => {
    mocks.cronForeignList.mockResolvedValueOnce([JOB]).mockResolvedValueOnce([]);
    mocks.cronForeignAdopt.mockResolvedValue({});
    mocks.ask.mockResolvedValue(true);
    mounted = mount(createElement(ForeignCronSection));
    await flush();
    click(button("Run on this device instead"));
    await flush();
    await flush();
    expect(mocks.cronForeignAdopt).toHaveBeenCalledWith("job-1");
    expect(mocks.cronForeignRemove).not.toHaveBeenCalled();
    expect(mounted.container.textContent).not.toContain("disk report");
  });

  it("asks for a target when the job's conversation is not here", async () => {
    mocks.cronForeignList.mockResolvedValueOnce([{ ...JOB, needsTarget: true }]).mockResolvedValueOnce([]);
    mocks.cronForeignAdopt.mockResolvedValue({});
    mocks.assetList.mockResolvedValue([{ id: "web", name: "web server", kind: "ssh" }, { id: "db", name: "orders", kind: "mysql" }]);
    mocks.ask.mockResolvedValue(true);
    mounted = mount(createElement(ForeignCronSection));
    await flush();
    click(button("Run on this device instead"));
    await flush();
    await flush();
    expect(mocks.cronForeignAdopt).not.toHaveBeenCalled();
    expect(button("Run here").disabled).toBe(true);
    click(mounted.container.querySelector<HTMLElement>('[aria-label="Host for this task"]')!);
    await flush();
    const options = [...document.querySelectorAll<HTMLElement>('[role="option"]')];
    expect(options.map((option) => option.textContent)).toEqual(["No fixed host", "web server"]);
    click(options[1]);
    await flush();
    click(button("Run here"));
    await flush();
    await flush();
    expect(mocks.cronForeignAdopt).toHaveBeenCalledWith("job-1", { assetId: "web" });
  });

  it("keeps the job when removal is not confirmed and renders nothing without foreign jobs", async () => {
    mocks.cronForeignList.mockResolvedValue([JOB]);
    mocks.ask.mockResolvedValue(false);
    mounted = mount(createElement(ForeignCronSection));
    await flush();
    click(removeButton());
    await flush();
    expect(mocks.cronForeignRemove).not.toHaveBeenCalled();
    mounted.unmount();

    mocks.cronForeignList.mockResolvedValue([]);
    mounted = mount(createElement(ForeignCronSection));
    await flush();
    expect(mounted.container.textContent).toBe("");
  });
});
