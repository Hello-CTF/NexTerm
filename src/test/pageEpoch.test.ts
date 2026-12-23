import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createWailsMock, type WailsMock } from "./wailsMock";

const START = "main.Service.StartPage";
let runtime: WailsMock;
let storage: Map<string, string>;
const reload = vi.fn();

function stubPage(desktop: boolean) {
  vi.stubGlobal("window", { __NEXTERM_TRANSPORT__: desktop ? "desktop" : "web" });
}

beforeEach(() => {
  vi.resetModules();
  reload.mockReset();
  storage = new Map();
  vi.stubGlobal("sessionStorage", {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => void storage.set(key, value),
    removeItem: (key: string) => void storage.delete(key),
  });
  vi.stubGlobal("location", { reload });
  runtime = createWailsMock();
  runtime.Events.On.mockImplementation(() => vi.fn());
  vi.doMock("@wailsio/runtime", () => runtime);
});

afterEach(() => {
  vi.doUnmock("@wailsio/runtime");
  vi.unstubAllGlobals();
});

describe("page epoch", () => {
  it("announces the page once, before the first channel is subscribed, and puts the epoch in channel ids", async () => {
    stubPage(true);
    let announced!: () => void;
    runtime.Call.ByName.mockImplementation(() => new Promise<void>((resolve) => { announced = resolve; }));
    const { newWailsChannel, startPage } = await import("../ipc/wails");
    const PAGE_EPOCH = (await import("../ipc/pageEpoch")).pageEpoch();

    void startPage();
    const channels = [newWailsChannel(), newWailsChannel()];
    await vi.waitFor(() => expect(runtime.Call.ByName).toHaveBeenCalled());
    await new Promise((resolve) => setTimeout(resolve, 10));
    expect(runtime.Events.On).not.toHaveBeenCalled();
    announced();
    await Promise.all(channels.map((channel) => channel.ready));

    expect(runtime.Call.ByName.mock.calls).toEqual([[START, PAGE_EPOCH, ""]]);
    expect(PAGE_EPOCH).toMatch(/^[0-9a-z]{19}$/);
    for (const channel of channels) expect(channel.id.startsWith(`page-${PAGE_EPOCH}-`)).toBe(true);
    expect(channels[0].id).not.toBe(channels[1].id);
  });

  it("gives every load a later epoch, also at the same time and after the clock stepped back", async () => {
    stubPage(true);
    const now = vi.spyOn(Date, "now").mockReturnValue(1_800_000_000_000);
    const load = async () => {
      vi.resetModules();
      return (await import("../ipc/pageEpoch")).pageEpoch().slice(0, 11);
    };
    const first = await load();
    expect(parseInt(first, 36)).toBe(1_800_000_000_000_000);
    const second = await load();
    now.mockReturnValue(1_700_000_000_000);
    const third = await load();
    now.mockRestore();
    expect(second > first).toBe(true);
    expect(third > second).toBe(true);
  });

  it("subscribes channels when the announcement gets no answer", async () => {
    stubPage(true);
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    runtime.Call.ByName.mockImplementation(() => new Promise(() => {}));
    const { newWailsChannel } = await import("../ipc/wails");
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      const { ready } = newWailsChannel();
      while (runtime.Call.ByName.mock.calls.length === 0) await vi.dynamicImportSettled();
      expect(runtime.Events.On).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(5000);
      await ready;
    } finally {
      vi.useRealTimers();
    }
    expect(runtime.Events.On).toHaveBeenCalledTimes(1);
    expect(warn).toHaveBeenCalled();
  });

  it("reports the reason of a reload the interface started to the next load only", async () => {
    stubPage(true);
    await (await import("../ipc/wails")).startPage();
    (await import("../ipc/pageEpoch")).reloadPage("language");
    expect(reload).toHaveBeenCalledTimes(1);

    for (const reason of ["language", ""]) {
      vi.resetModules();
      runtime.Call.ByName.mockReset();
      await (await import("../ipc/wails")).startPage();
      expect(runtime.Call.ByName).toHaveBeenCalledWith(START, expect.any(String), reason);
    }
  });

  it("still subscribes channels when the announcement fails", async () => {
    stubPage(true);
    vi.spyOn(console, "warn").mockImplementation(() => {});
    runtime.Call.ByName.mockRejectedValue(new Error("no such method"));
    const { newWailsChannel } = await import("../ipc/wails");
    await newWailsChannel().ready;
    expect(runtime.Events.On).toHaveBeenCalledTimes(1);
  });

  it("loads with the i18n module without settling the transport", async () => {
    vi.stubGlobal("window", {});
    await import("../i18n");
    stubPage(true);
    expect((await import("../ipc/env")).DESKTOP).toBe(true);
  });

  it("only reloads in browser mode", async () => {
    stubPage(false);
    (await import("../ipc/pageEpoch")).reloadPage("module load failed");
    expect(reload).toHaveBeenCalledTimes(1);
    expect(storage.size).toBe(0);
  });
});
