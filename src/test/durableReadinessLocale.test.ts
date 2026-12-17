import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("../ipc/commands", () => ({
  sessionApi: { prepareDurable: vi.fn(async () => ({ state: "unavailable", reason: "Backend says no" })) },
}));
vi.mock("../app/preferences", () => ({
  getTerminalPrefs: () => ({ defaultMode: "durable" }),
  waitAccountPreferences: () => null,
}));

import { fallbackTerminalReason, forgetDurableReadiness } from "../app/store";
import { applyLocale } from "../i18n";
import { applyEnglish } from "./english";

describe("persistent terminal readiness reason", () => {
  afterEach(() => {
    forgetDurableReadiness();
    applyEnglish();
  });

  it("shows the backend reason in the interface language", async () => {
    applyLocale("zh-CN", { "Persistent terminal component unavailable": "持久终端组件不可用" }, { "Backend says no": "后端拒绝" });
    const reason = await fallbackTerminalReason("s1", { fallbackNotice: false, kind: "ssh" });
    expect(reason).toContain("后端拒绝");
    expect(reason).not.toContain("Backend says no");
  });
});
