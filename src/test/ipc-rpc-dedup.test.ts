import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

interface Pending {
  cmd: string;
  args: unknown;
  signal?: AbortSignal | null;
  respond: (body: unknown) => void;
}

// Each fetch stays pending until the test answers it, so overlap is deterministic.
function deferredRpc() {
  const pending: Pending[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(
      (_url: string, init: RequestInit) =>
        new Promise((resolve) => {
          const sent = JSON.parse(String(init.body)) as { cmd: string; args: unknown };
          pending.push({
            cmd: sent.cmd,
            args: sent.args,
            signal: init.signal,
            respond: (body) =>
              resolve({ ok: true, status: 200, text: async () => JSON.stringify(body) }),
          });
        }),
    ),
  );
  return pending;
}

async function load() {
  const commands = await import("../ipc/commands");
  const authApi = await import("../ipc/authApi");
  const epoch = await import("../ipc/authSessionEpoch");
  authApi.setCsrfToken("csrf", "tag");
  return { commands, epoch };
}

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

beforeEach(() => {
  vi.resetModules();
  vi.stubGlobal("window", { __NEXTERM_TRANSPORT__: "web", location: { search: "" } });
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("web /rpc in-flight read sharing", () => {
  it("sends one request for concurrent identical reads and gives each waiter its own copy", async () => {
    const pending = deferredRpc();
    const { commands } = await load();

    const first = commands.assetApi.list();
    const second = commands.assetApi.list();
    await flush();
    expect(pending).toHaveLength(1);
    pending[0].respond({ ok: true, data: [{ id: "a" }] });

    const [a, b] = (await Promise.all([first, second])) as unknown as { id: string }[][];
    expect(a).toEqual([{ id: "a" }]);
    expect(a).not.toBe(b);
    a[0].id = "mutated";
    expect(b[0].id).toBe("a");
  });

  it("still gives each waiter an independent copy where structuredClone does not exist", async () => {
    vi.stubGlobal("structuredClone", undefined);
    const pending = deferredRpc();
    const { commands } = await load();

    const first = commands.assetApi.list();
    const second = commands.assetApi.list();
    await flush();
    expect(pending).toHaveLength(1);
    pending[0].respond({ ok: true, data: [{ id: "a" }] });

    const [a, b] = (await Promise.all([first, second])) as unknown as { id: string }[][];
    expect(a).toEqual([{ id: "a" }]);
    expect(a).not.toBe(b);
    a[0].id = "mutated";
    expect(b[0].id).toBe("a");
  });

  it("starts a new request after a caller gave up, and leaves the other waiters their answer", async () => {
    const pending = deferredRpc();
    const { commands } = await load();
    const listing = (name: string) => ({ ok: true, data: [{ name, path: `/x/${name}`, kind: "file" }] });
    const impatient = new AbortController();

    const abandoned = commands.fsApi.list("s", "/x", impatient.signal);
    const patient = commands.fsApi.list("s", "/x");
    await flush();
    expect(pending).toHaveLength(1);
    impatient.abort();
    await expect(abandoned).rejects.toMatchObject({ code: "cancelled" });
    expect(pending[0].signal?.aborted).toBe(false);

    const again = commands.fsApi.list("s", "/x");
    await flush();
    expect(pending).toHaveLength(2);
    pending[0].respond(listing("old"));
    pending[1].respond(listing("new"));
    expect((await patient)[0].name).toBe("old");
    expect((await again)[0].name).toBe("new");
  });

  it("cancels the request itself once nobody waits for it", async () => {
    const pending = deferredRpc();
    const { commands } = await load();
    const only = new AbortController();
    const abandoned = commands.fsApi.list("s", "/x", only.signal);
    await flush();
    only.abort();
    await expect(abandoned).rejects.toMatchObject({ code: "cancelled" });
    expect(pending[0].signal?.aborted).toBe(true);
  });

  it("does not share reads with different args or different commands", async () => {
    const pending = deferredRpc();
    const { commands } = await load();

    void commands.assetApi.get("a");
    void commands.assetApi.get("b");
    void commands.assetApi.list();
    await flush();

    expect(pending.map((p) => p.cmd)).toEqual(["asset_get", "asset_get", "asset_list"]);
  });

  it("shares polled list reads such as the forward list and the privacy status", async () => {
    const pending = deferredRpc();
    const { commands } = await load();

    const lists = [commands.forwardApi.list(), commands.forwardApi.list()];
    const statuses = [commands.call("ai_privacy_status", {}), commands.call("ai_privacy_status", {})];
    await flush();
    expect(pending.map((p) => p.cmd).sort()).toEqual(["ai_privacy_status", "forward_list"]);
    for (const p of pending) p.respond({ ok: true, data: p.cmd === "forward_list" ? [] : { config: {} } });

    await expect(Promise.all(lists)).resolves.toEqual([[], []]);
    await expect(Promise.all(statuses)).resolves.toEqual([{ config: {} }, { config: {} }]);
  });

  it("rejects every waiter when the shared request fails", async () => {
    const pending = deferredRpc();
    const { commands } = await load();

    const first = commands.assetApi.list();
    const second = commands.assetApi.list();
    await flush();
    pending[0].respond({ ok: false, error: { code: "internal", message: "boom" } });

    await expect(first).rejects.toMatchObject({ code: "internal", message: "boom" });
    await expect(second).rejects.toMatchObject({ code: "internal", message: "boom" });
    void commands.assetApi.list();
    await flush();
    expect(pending).toHaveLength(2);
  });

  it("does not deliver a result across an auth session epoch change", async () => {
    const pending = deferredRpc();
    const { commands, epoch } = await load();

    const before = commands.assetApi.list();
    await flush();
    epoch.advanceAuthSessionEpoch();
    const after = commands.assetApi.list();
    await flush();
    expect(pending).toHaveLength(2);

    pending[0].respond({ ok: true, data: [{ id: "old-account" }] });
    pending[1].respond({ ok: true, data: [{ id: "new-account" }] });
    await expect(before).rejects.toMatchObject({ code: "account_changed" });
    await expect(after).resolves.toEqual([{ id: "new-account" }]);
  });

  it("never deduplicates writes and does not let a read started after a write join an earlier read", async () => {
    const pending = deferredRpc();
    const { commands } = await load();

    void commands.assetApi.list();
    await flush();
    void commands.assetApi.delete("a");
    void commands.assetApi.delete("a");
    void commands.assetApi.list();
    await flush();

    expect(pending.map((p) => p.cmd)).toEqual(["asset_list", "asset_delete", "asset_delete", "asset_list"]);
  });
});

describe("desktop IPC in-flight read sharing", () => {
  it("shares concurrent sync_status and sync_link_get calls on desktop and gives each waiter its own copy", async () => {
    const calls: Array<{ cmd: string; resolve: (value: unknown) => void }> = [];
    vi.stubGlobal("window", { __NEXTERM_TRANSPORT__: "desktop" });
    vi.doMock("../ipc/wails", () => ({
      callDesktop: vi.fn((cmd: string) => new Promise((resolve) => {
        calls.push({ cmd, resolve });
      })),
    }));
    const commands = await import("../ipc/commands");

    const firstStatus = commands.syncApi.status();
    const secondStatus = commands.syncApi.status();
    const firstLink = commands.syncApi.linkGet();
    const secondLink = commands.syncApi.linkGet();
    await flush();
    expect(calls.map((call) => call.cmd).sort()).toEqual(["sync_link_get", "sync_status"]);

    for (const call of calls) {
      call.resolve(call.cmd === "sync_status" ? { loggedIn: true, username: "alice" } : { url: "https://sync.invalid", username: "alice" });
    }
    const [statusA, statusB, linkA, linkB] = await Promise.all([firstStatus, secondStatus, firstLink, secondLink]);
    expect(statusA).toEqual({ loggedIn: true, username: "alice" });
    expect(statusA).not.toBe(statusB);
    expect(linkA).not.toBe(linkB);

    // Settled reads do not cache: a later read goes to the backend again.
    const next = commands.syncApi.status();
    await flush();
    expect(calls).toHaveLength(3);
    calls[2].resolve({ loggedIn: false });
    await expect(next).resolves.toEqual({ loggedIn: false });
  });
});
