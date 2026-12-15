import { describe, expect, it } from "vitest";
import { toolLabel } from "../../features/ai/panel/aiConfirmLabels";

describe("scheduled job tool labels", () => {
  it("names the scheduled job tools in words instead of raw tool names", () => {
    expect(toolLabel("schedule_job")).toBe("Create scheduled job");
    expect(toolLabel("list_scheduled_jobs")).toBe("View scheduled jobs");
    expect(toolLabel("cancel_scheduled_job")).toBe("Delete scheduled job");
  });
});
