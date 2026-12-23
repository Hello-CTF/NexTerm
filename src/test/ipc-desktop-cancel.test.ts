import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { createWailsMock, type WailsMock } from "./wailsMock";

let runtime: WailsMock;

beforeEach(() => {
  vi.resetModules();
  vi.stubGlobal("window", undefined);
  runtime = createWailsMock();
  vi.doMock("@wailsio/runtime", () => runtime);
});

afterEach(() => {
  vi.doUnmock("@wailsio/runtime");
  vi.unstubAllGlobals();
});

it("marks a terminal tab as closing for its views, until it is attached again", async () => {
  const { terminalApi } = await import("../ipc/commands");
  const { tabIsClosing } = await import("../ipc/closingTabs");
  runtime.Call.ByName.mockResolvedValue({ ok: true, data: { tabId: "k" } });
  const closing = terminalApi.closeTab("k", "detach", "s");
  expect(tabIsClosing("k", () => undefined)).toBe(true);
  await closing;
  expect(tabIsClosing("k", () => undefined)).toBe(true);
  await terminalApi.attachTab("k", undefined);
  expect(tabIsClosing("k", () => undefined)).toBe(false);
});

it("cancels the native call of a listing that was given up", async () => {
  const cancel = vi.fn();
  runtime.Call.ByName.mockReturnValue(Object.assign(new Promise(() => undefined), { cancel }));
  const { fsApi } = await import("../ipc/commands");
  const controller = new AbortController();
  const listing = fsApi.list("s", "/x", controller.signal);
  await vi.waitFor(() => expect(runtime.Call.ByName).toHaveBeenCalledTimes(1));
  expect(cancel).not.toHaveBeenCalled();
  controller.abort();
  await expect(listing).rejects.toMatchObject({ code: "cancelled" });
  expect(cancel).toHaveBeenCalledTimes(1);
});
