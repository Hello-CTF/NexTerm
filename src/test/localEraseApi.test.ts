import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ call: vi.fn() }));
vi.mock("../ipc/commands", () => ({ call: mocks.call }));

import { localEraseApi } from "../ipc/localEraseApi";

beforeEach(() => {
  mocks.call.mockReset();
});

describe("localEraseApi", () => {
  it("prepares the erase and returns the backend result", async () => {
    const result = { remoteSignOut: "revoked", canRestart: true };
    mocks.call.mockResolvedValue(result);
    await expect(localEraseApi.prepare()).resolves.toBe(result);
    expect(mocks.call).toHaveBeenCalledWith("local_data_erase_prepare");
  });

  it("restarts through the restart command", async () => {
    mocks.call.mockResolvedValue(null);
    await localEraseApi.restart();
    expect(mocks.call).toHaveBeenCalledWith("local_data_erase_restart", {});
  });

  it("passes the screen a mobile app shows after the erase", async () => {
    mocks.call.mockResolvedValue({});
    const screen = { lang: "ja", title: "a", body: "b", incomplete: "c" };
    await localEraseApi.restart(screen);
    expect(mocks.call).toHaveBeenCalledWith("local_data_erase_restart", screen);
  });
});
