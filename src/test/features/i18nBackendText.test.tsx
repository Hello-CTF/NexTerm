/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ call: vi.fn() }));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, call: mocks.call };
});

afterEach(async () => {
  vi.resetModules();
  const { applyEnglish } = await import("../english");
  applyEnglish();
});

describe("backend text rendered outside errors", () => {
  it("translates the reason a startup recovery skipped a device", async () => {
    vi.resetModules();
    const i18n = await import("../../i18n");
    const ui = (await import("../../i18n/locales/zh-CN/ui.json")).default;
    const server = (await import("../../i18n/locales/zh-CN/server.json")).default;
    i18n.applyLocale("zh-CN", ui, server);
    mocks.call.mockResolvedValue([
      { assetId: "a1", skipped: "No auto-start rules" },
      { assetId: "a2", error: "Duplicate device" },
    ]);
    const { createForwardSettingsIpcApi } = await import("../../features/forward/forwardSettingsIpc");
    await expect(createForwardSettingsIpcApi().recoverNow()).rejects.toThrow(/a2: 重复设备/);
    expect(server["Duplicate device"]).toBe("重复设备");
  });

  it("translates a skip reason inside the failure summary", async () => {
    vi.resetModules();
    const i18n = await import("../../i18n");
    const ui = (await import("../../i18n/locales/zh-CN/ui.json")).default;
    const server = (await import("../../i18n/locales/zh-CN/server.json")).default;
    i18n.applyLocale("zh-CN", ui, server);
    mocks.call.mockResolvedValue([
      { assetId: "a1", skipped: "No auto-start rules" },
      { assetId: "a2", error: "boom" },
    ]);
    const { createForwardSettingsIpcApi } = await import("../../features/forward/forwardSettingsIpc");
    await expect(createForwardSettingsIpcApi().recoverNow()).rejects.toThrow(/没有自动启动规则/);
  });
});
