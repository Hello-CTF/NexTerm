// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";

const openURL = vi.hoisted(() => vi.fn(() => Promise.resolve()));
vi.mock("@wailsio/runtime", () => ({ Browser: { OpenURL: openURL } }));

import { openExternalURL } from "../ipc/wails";

const page = window as unknown as { wails?: unknown };

afterEach(() => {
  delete page.wails;
  openURL.mockClear();
});

it("opens links through the Android shell and reports a refusal", async () => {
  const openExternal = vi.fn(() => Promise.resolve(true));
  page.wails = { openExternal };
  await openExternalURL("https://example.com/a");
  expect(openExternal).toHaveBeenCalledWith("https://example.com/a");
  openExternal.mockResolvedValue(false);
  await expect(openExternalURL("ftp://example.com")).rejects.toMatchObject({ message: "No app on this device can open this link" });
  expect(openURL).not.toHaveBeenCalled();
});

it("keeps the Wails call on the other platforms", async () => {
  await openExternalURL("https://example.com/a");
  expect(openURL).toHaveBeenCalledWith("https://example.com/a");
});
