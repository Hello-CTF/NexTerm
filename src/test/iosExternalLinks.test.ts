// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ openURL: vi.fn(() => Promise.resolve()), call: vi.fn() }));
vi.mock("@wailsio/runtime", () => ({ Browser: { OpenURL: mocks.openURL } }));
vi.mock("../ipc/bindings/github.com/Hello-CTF/NexTerm/cmd/nexterm-desktop/service", () => ({ Call: mocks.call }));
vi.mock("../ipc/env", async (importOriginal) => ({ ...(await importOriginal<typeof import("../ipc/env")>()), DESKTOP: true }));

import { openExternalURL } from "../ipc/wails";

function device(userAgent: string, maxTouchPoints = 5): void {
  vi.spyOn(navigator, "userAgent", "get").mockReturnValue(userAgent);
  Object.defineProperty(navigator, "maxTouchPoints", { value: maxTouchPoints, configurable: true });
}

beforeEach(() => {
  mocks.openURL.mockClear();
  mocks.call.mockReset().mockResolvedValue({ ok: true, data: null });
});
afterEach(() => vi.restoreAllMocks());

it.each(["Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X)", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)"])(
  "opens links through the backend in the iOS app: %s",
  async (userAgent) => {
    device(userAgent);
    await openExternalURL("https://example.com/a");
    expect(mocks.call).toHaveBeenCalledWith({ cmd: "open_external_url", args: { url: "https://example.com/a" } });
    expect(mocks.openURL).not.toHaveBeenCalled();
  },
);

it("reports a refused address", async () => {
  device("Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X)");
  mocks.call.mockResolvedValue({ ok: false, error: { code: "bad_param", message: "refused" } });
  await expect(openExternalURL("tel:112")).rejects.toMatchObject({ message: "refused" });
});

it("keeps the Wails call on a Mac", async () => {
  device("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", 0);
  await openExternalURL("https://example.com/a");
  expect(mocks.openURL).toHaveBeenCalledWith("https://example.com/a");
  expect(mocks.call).not.toHaveBeenCalled();
});
