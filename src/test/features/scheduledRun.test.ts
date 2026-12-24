import { describe, expect, it } from "vitest";
import { reloadWindowStart, scheduledRunAction, scheduledRunLabel, scheduledRunSkippedText } from "../../features/ai/scheduledRun";
import { appendNotice, historyToItems, createConversation } from "../../features/ai/conversation";
import { applyLocale } from "../../i18n";

describe("scheduledRunAction", () => {
  it("reloads an idle panel when a run starts or finishes in its conversation", () => {
    expect(scheduledRunAction({ conversationId: "c-1", phase: "started" }, "c-1", false)).toBe("reload");
    expect(scheduledRunAction({ conversationId: "c-1", phase: "finished" }, "c-1", false)).toBe("reload");
  });

  it("leaves a panel with a live run of its own alone", () => {
    expect(scheduledRunAction({ conversationId: "c-1", phase: "finished" }, "c-1", true)).toBe("ignore");
  });

  it("ignores other conversations and unknown phases", () => {
    expect(scheduledRunAction({ conversationId: "c-2", phase: "started" }, "c-1", false)).toBe("ignore");
    expect(scheduledRunAction({ conversationId: "c-1", phase: "started" }, undefined, false)).toBe("ignore");
    expect(scheduledRunAction({ conversationId: "c-1", phase: "other" }, "c-1", false)).toBe("ignore");
  });

  it("notes a skipped run even while the panel is busy", () => {
    expect(scheduledRunAction({ conversationId: "c-1", phase: "skipped" }, "c-1", true)).toBe("skipped");
  });
});

describe("scheduled run markers", () => {
  it("names the job in the label and the skip note", () => {
    expect(scheduledRunLabel("盯窗口", undefined)).toContain("盯窗口");
    expect(scheduledRunSkippedText("盯窗口", undefined)).toContain("盯窗口");
  });

  it("writes the time in the interface language", () => {
    const at = new Date(2026, 2, 5, 14, 30).getTime();
    applyLocale("de", {}, {});
    const german = scheduledRunLabel("x", at);
    applyLocale("en", {}, {});
    expect(german).toContain("05.03.2026, 14:30:00");
    expect(scheduledRunLabel("x", at)).toContain("Mar 5, 2026");
  });

  it("marks a saved cron prompt as scheduled with the job name and time", () => {
    const items = historyToItems(createConversation(), [
      { id: "m1", role: "user", content: { role: "user", content: "check", jobId: "j1", source: "cron", triggerName: "盯窗口", triggerAt: 1700000000000 } },
    ] as never);
    expect(items[0]).toMatchObject({ role: "user", scheduled: true, triggerName: "盯窗口", triggerAt: 1700000000000 });
  });

  it("appends a transient notice item", () => {
    const state = appendNotice(createConversation(), "skipped");
    expect(state.items.at(-1)).toMatchObject({ role: "notice", text: "skipped" });
  });
});

describe("reloadWindowStart", () => {
  it("keeps older pages the reader loaded when the conversation reloads", () => {
    expect(reloadWindowStart(40, 10, true)).toBe(10);
    expect(reloadWindowStart(40, 60, true)).toBe(40);
  });

  it("starts from the default window for a fresh open", () => {
    expect(reloadWindowStart(40, 10, false)).toBe(40);
  });
});
