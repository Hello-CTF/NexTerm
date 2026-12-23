/** @vitest-environment jsdom */
import { beforeEach, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { flushMacrotask, flushUntil, mount } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({ devices: vi.fn(), assets: vi.fn() }));
vi.mock("../../features/fleet/clients", () => ({ fleetClient: () => ({ devices: mocks.devices }) }));
vi.mock("../../features/fleet/useFleetAccount", () => ({ useFleetAccount: () => ({ loading: false, userId: "u1", isAdmin: false }) }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), { assetApi: { list: mocks.assets } });
});

import { useHostLabeler } from "../../features/hosts/hostLabel";

const devices = (seen: number, name = "build-box") => ({
  devices: [{ id: "d1", name, last_seen_at: seen, agent: { last_seen_at: seen } }],
});

beforeEach(() => vi.resetAllMocks());

it("renders for a renamed device, not for one that was merely seen again", async () => {
  mocks.assets.mockResolvedValue([]);
  mocks.devices.mockResolvedValue(devices(1));
  let renders = 0;
  function Label() {
    const label = useHostLabeler();
    renders += 1;
    return createElement("p", null, label("device/d1"));
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = mount(createElement(QueryClientProvider, { client }, createElement(Label)));
  const refetch = () => act(async () => {
    await client.refetchQueries({ queryKey: ["fleet-devices"] });
    // React Query tells its observers in a later task.
    await flushMacrotask();
    await flushMacrotask();
  });
  try {
    await flushUntil(() => view.container.textContent === "build-box");
    const settled = renders;
    mocks.devices.mockResolvedValue(devices(2));
    await refetch();
    mocks.devices.mockResolvedValue(devices(3));
    await refetch();
    expect(mocks.devices).toHaveBeenCalledTimes(3);
    expect(renders).toBe(settled);

    mocks.devices.mockResolvedValue(devices(4, "renamed"));
    await refetch();
    await flushUntil(() => view.container.textContent === "renamed");
  } finally {
    view.unmount();
  }
});
