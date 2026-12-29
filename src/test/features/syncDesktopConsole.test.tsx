/** @vitest-environment jsdom */
// Desktop account sync console: after login (link established) shows sync status / sync-content toggles / sync now;
// logged out shows only the login card, no sync console and no opt-in reads.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, flushUntil, mount, type MountedView } from "./reactTestUtils";
import { formatTime } from "../../ui/format";
import { applyLocale, type Catalog } from "../../i18n";
import serverCatalog from "../../i18n/locales/zh-CN/server.json";
import uiCatalog from "../../i18n/locales/zh-CN/ui.json";
import { applyEnglish } from "../english";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    linkGet: vi.fn(),
    status: vi.fn(),
    wake: vi.fn(),
    kindOptInGet: vi.fn(),
    kindOptInSet: vi.fn(),
    compare: vi.fn(),
    repair: vi.fn(),
    ask: vi.fn(),
    roundCompleteHandlers: [] as Array<(payload: unknown) => void>,
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    syncApi: {
      ...actual.syncApi,
      linkGet: mocks.linkGet,
      status: mocks.status,
      wake: mocks.wake,
      kindOptInGet: mocks.kindOptInGet,
      kindOptInSet: mocks.kindOptInSet,
    },
  };
});
vi.mock("../../ipc/remoteApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/remoteApi")>();
  return {
    ...actual,
    syncCompareApi: { ...actual.syncCompareApi, compare: mocks.compare, repairUndecryptable: mocks.repair },
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/dialogs")>()),
  ask: mocks.ask,
}));
vi.mock("../../ipc/events", () => ({
  listenEvent: vi.fn((event: string, handler: (payload: unknown) => void) => {
    if (event === "sync://round-complete") mocks.roundCompleteHandlers.push(handler);
    return Promise.resolve(() => {
      const index = mocks.roundCompleteHandlers.indexOf(handler);
      if (index >= 0) mocks.roundCompleteHandlers.splice(index, 1);
    });
  }),
}));
vi.mock("../../features/settings/AuthCard", () => ({ AuthCard: () => null }));
vi.mock("../../features/settings/AccountCard", () => ({ AccountCard: () => null }));

import { SyncCard } from "../../features/settings/SyncCard";
import { useUi } from "../../app/store";

const LINK = { url: "https://nexterm.example.com", username: "alice", insecure: false, hasPassword: true, verifiedAt: 1700000000000, lastError: "" };
const OPT_IN = { knownHost: true, aiProfile: false, aiPermission: true, aiGrant: false, preferences: false, stateRules: false, skills: false, memory: false, cron: false, voice: false };

// The sync toggles live in a secondary dialog; open it from the summary row.
function openOptInDialog(): void {
  const manage = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Manage sync items");
  if (!manage) throw new Error("manage sync items button not found");
  click(manage as HTMLButtonElement);
}

let mounted: MountedView | undefined;

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

async function waitForConsole(extraText?: string): Promise<void> {
  await flushUntil(() =>
    document.body.textContent?.includes("Sync now") === true &&
    document.body.textContent?.includes("1 / 9 on") === true &&
    document.body.textContent?.includes("0 items on the server") === true &&
    (!extraText || document.body.textContent.includes(extraText)),
  );
}

function fireRoundComplete(): void {
  act(() => {
    for (const handler of [...mocks.roundCompleteHandlers]) handler({});
  });
}

function seedLoggedIn(statusPatch: Record<string, unknown> = {}) {
  mocks.linkGet.mockResolvedValue(LINK);
  mocks.status.mockResolvedValue({
    configured: true,
    loggedIn: true,
    username: "alice",
    userId: "u-1",
    head: "head-1",
    seq: 7,
    verifiedAt: 1700000000000,
    lastError: "",
    ...statusPatch,
  });
  mocks.kindOptInGet.mockResolvedValue({ ...OPT_IN });
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.roundCompleteHandlers.length = 0;
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast });
  mocks.wake.mockResolvedValue(undefined);
  mocks.compare.mockResolvedValue({ rows: [], remote: 0, warnings: [], userId: "u-1", compareToken: "compare-1" });
  mocks.repair.mockResolvedValue({ repaired: true });
  mocks.ask.mockResolvedValue(true);
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.useRealTimers();
});

describe("Desktop account sync console", () => {
  it("requires confirmation and uses the compared remote and local versions to repair an undecryptable object", async () => {
    seedLoggedIn();
    mocks.compare.mockResolvedValue({
      userId: "u-1", compareToken: "compare-1", remote: 1, warnings: [],
      rows: [{ id: "asset-1", kind: "asset", name: "我的主机", state: "remote-undecryptable",
        remoteSeq: 7, remoteBlobHash: "blob-hash", localPayloadHash: "payload-hash" }],
    });
    mounted = withClient(createElement(SyncCard));
    await flushUntil(() => (document.body.textContent ?? "").includes("1 difference"));
    click([...document.querySelectorAll("button")].find((button) => button.textContent?.includes("Comparison details")) as HTMLButtonElement);
    click([...document.querySelectorAll("button")].find((button) => button.textContent?.includes("Repair with this device's copy")) as HTMLButtonElement);
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    expect(mocks.ask.mock.calls[0][0]).toContain("我的主机");
    await flushUntil(() => mocks.repair.mock.calls.length === 1);
    expect(mocks.repair).toHaveBeenCalledWith({
      id: "asset-1", action: "restore-local", userId: "u-1", compareToken: "compare-1",
      remoteSeq: 7, remoteBlobHash: "blob-hash", localKind: "asset", localPayloadHash: "payload-hash",
    });
    expect(mocks.toast).toHaveBeenCalledWith("success", "Server data repaired with this device's copy");
  });

  it("does not modify the cloud when the user cancels clearing a cloud-only object", async () => {
    seedLoggedIn();
    mocks.ask.mockResolvedValue(false);
    mocks.compare.mockResolvedValue({
      userId: "u-1", compareToken: "compare-1", remote: 1, warnings: [],
      rows: [{ id: "cloud-1", kind: "", name: "cloud-1", state: "remote-undecryptable",
        remoteSeq: 8, remoteBlobHash: "blob-hash" }],
    });
    mounted = withClient(createElement(SyncCard));
    await flushUntil(() => (document.body.textContent ?? "").includes("1 difference"));
    click([...document.querySelectorAll("button")].find((button) => button.textContent?.includes("Comparison details")) as HTMLButtonElement);
    click([...document.querySelectorAll("button")].find((button) => button.textContent?.includes("Clear server copy")) as HTMLButtonElement);
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    expect(mocks.repair).not.toHaveBeenCalled();
  });

  it("renders only the login card when logged out, without the sync console or opt-in reads", async () => {
    mocks.linkGet.mockResolvedValue({ url: "", username: "", insecure: false, hasPassword: false, verifiedAt: 0, lastError: "" });
    mocks.status.mockResolvedValue({ configured: false, loggedIn: false, seq: 0, verifiedAt: 0, lastError: "" });
    mounted = withClient(createElement(SyncCard));
    await act(async () => {
      await flush();
    });

    expect(document.body.textContent).toContain("Server account");
    expect(document.body.textContent).not.toContain("Account sync");
    expect(document.body.textContent).not.toContain("Sync now");
    expect(mocks.kindOptInGet).not.toHaveBeenCalled();
  });

  it("shows the sync console after login with shared title, status rows, and guide, plus IPC-backed toggle summary and checked state", async () => {
    seedLoggedIn();
    mounted = withClient(createElement(SyncCard));
    await waitForConsole();

    const text = document.body.textContent ?? "";
    expect(text).toContain("Auto sync");
    expect(text).toContain("Every 60 seconds");
    expect(text).toContain("1 / 9 on; not enabled: AI model profiles, AI permissions (partial), Appearance and shortcuts, Status rules, AI skills, AI memory, Voice input, Scheduled tasks");
    openOptInDialog();

    const consoleCard = [...document.querySelectorAll("section.nx-card")].find((c) => c.textContent?.includes("Sync now"));
    expect(consoleCard?.querySelector(".nx-card-title")?.textContent).toBe("Account sync");
    expect(consoleCard?.textContent).toContain("Data syncs automatically between this device and the server.");
    expect(consoleCard?.textContent).toContain("0 items on the server");

    const knownHost = [...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')].find(
      (c) => c.closest("label")?.textContent?.includes("Sync known hosts"),
    );
    const aiProfile = [...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')].find(
      (c) => c.closest("label")?.textContent?.includes("Sync AI model profiles"),
    );
    expect(knownHost?.checked).toBe(true);
    expect(aiProfile?.checked).toBe(false);
  });

  it("calls kindOptInSet when a toggle changes and refreshes from the returned value", async () => {
    seedLoggedIn();
    mocks.kindOptInSet.mockResolvedValue({ ...OPT_IN, knownHost: false });
    mounted = withClient(createElement(SyncCard));
    await waitForConsole();

    openOptInDialog();
    const knownHost = [...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')].find(
      (c) => c.closest("label")?.textContent?.includes("Sync known hosts"),
    )!;
    click(knownHost);
    await flushUntil(() =>
      mocks.kindOptInSet.mock.calls.length === 1 &&
      document.body.textContent?.includes("0 / 9 on") === true && !knownHost.disabled,
    );
    expect(mocks.kindOptInSet).toHaveBeenCalledWith({ knownHost: false });
  });

  it("stays busy until the round completes, then reports the result", async () => {
    seedLoggedIn();
    mounted = withClient(createElement(SyncCard));
    await waitForConsole();
    await flushUntil(() => mocks.roundCompleteHandlers.length === 3); // the connection card, the sync card and the encrypted account

    const syncButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Sync now")) as HTMLButtonElement;
    click(syncButton);
    await flushUntil(() => mocks.wake.mock.calls.length === 1 && (document.body.textContent ?? "").includes("Syncing…"));
    expect(syncButton.disabled).toBe(true);
    expect(mocks.toast).not.toHaveBeenCalled();

    seedLoggedIn({ seq: 8, head: "head-2", lastSuccessAt: "2026-01-02T04:05:00.000Z" });
    fireRoundComplete();
    await flushUntil(() => !syncButton.disabled);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Synced. Changes from all devices have been merged.");
    expect(document.body.textContent).not.toContain("triggered");
  });

  it("reports an up-to-date round and a failed round in plain words", async () => {
    seedLoggedIn();
    mounted = withClient(createElement(SyncCard));
    await waitForConsole();
    await flushUntil(() => mocks.roundCompleteHandlers.length === 3); // the connection card, the sync card and the encrypted account
    const syncButton = () => [...document.querySelectorAll("button")].find((b) => /Sync now|Syncing/.test(b.textContent ?? "")) as HTMLButtonElement;

    click(syncButton());
    await flushUntil(() => mocks.wake.mock.calls.length === 1);
    fireRoundComplete();
    await flushUntil(() => !syncButton().disabled);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Up to date; there are no changes to sync.");

    click(syncButton());
    await flushUntil(() => mocks.wake.mock.calls.length === 2);
    seedLoggedIn({ lastError: "connection refused", lastAttemptAt: new Date(Date.now() + 1000).toISOString() });
    fireRoundComplete();
    await flushUntil(() => !syncButton().disabled);
    expect(mocks.toast).toHaveBeenCalledWith("error", "Sync failed: connection refused");
  });

  it("shows a failure that the backend wrote in the language of the interface", async () => {
    applyLocale("zh-CN", uiCatalog as Catalog, serverCatalog as Catalog);
    try {
      seedLoggedIn({ lastError: "Remote sign-in failed: Too many sign-in attempts. Try again in 30 s." });
      mounted = withClient(createElement(SyncCard));
      await flushUntil(() => (document.body.textContent ?? "").includes("远端登录失败: 登录尝试过于频繁，请在 30 秒"));
    } finally {
      applyEnglish();
    }
  });

  it("surfaces the previous sync failure from status.lastError", async () => {
    seedLoggedIn({ lastError: "connection refused" });
    mounted = withClient(createElement(SyncCard));
    await flushUntil(() => (document.body.textContent ?? "").includes("Last sync failed: connection refused"));
  });

  it("separates the sentences, also when the reason brings its own full stop", async () => {
    seedLoggedIn({ lastError: "The server did not answer.", lastSuccessAt: "2026-01-02T03:04:00.000Z" });
    mounted = withClient(createElement(SyncCard));
    await waitForConsole("Last sync failed");
    const text = document.body.textContent!;
    expect(text).toContain("the server. Last sync: ");
    expect(text).toContain("The server did not answer.Retrying next cycle."); // on two lines
    expect(text).not.toContain("..");
  });

  it.each(["needs_approval", "removed", "switched_elsewhere", "disabled"])("leaves the explanation to the encrypted account while it is %s, and compares again afterwards", async (encryption) => {
    seedLoggedIn({ encryption, lastError: "This account is encrypted. The data on this device is kept.", lastSuccessAt: "2026-01-02T03:04:00.000Z" });
    mocks.compare.mockRejectedValue(new Error("not approved"));
    mounted = withClient(createElement(SyncCard));
    await flushUntil(() => document.querySelector('[data-testid="sync-stopped"]') !== null && document.querySelector(`[data-encryption="${encryption}"]`) !== null);
    const text = () => document.body.textContent ?? "";
    for (const part of ["Last sync failed", "Failed to read for comparison", "Retrying next cycle", "Last failure", "Sync now", "Auto sync"]) expect(text()).not.toContain(part);
    expect(document.querySelectorAll(".nx-alert-danger")).toHaveLength(0);
    expect(text()).toContain("Manage sync items");

    const compared = mocks.compare.mock.calls.length;
    seedLoggedIn({ encryption: "active" });
    mocks.compare.mockResolvedValue({ rows: [], remote: 0, userId: "u-1", compareToken: "t" });
    fireRoundComplete();
    await waitForConsole();
    expect(mocks.compare.mock.calls.length).toBeGreaterThan(compared);
    expect(text()).not.toContain("Failed to read for comparison");
  });

  it("does not repeat the state of the encrypted account in the sign-in form", async () => {
    seedLoggedIn({ loggedIn: false, encryption: "needs_approval", lastError: "This account is encrypted." });
    mounted = withClient(createElement(SyncCard));
    await flushUntil(() => document.querySelector('[data-encryption="needs_approval"]') !== null);
    expect(document.body.textContent).not.toContain("Last failure");
  });

  it("refreshes the real lastSuccessAt after an automatic round completes", async () => {
    const initial = "2026-01-02T03:04:00.000Z";
    const completed = "2026-01-02T04:05:00.000Z";
    const initialText = `Last sync: ${formatTime(Date.parse(initial))}.`;
    const completedText = `Last sync: ${formatTime(Date.parse(completed))}.`;
    seedLoggedIn({ lastSuccessAt: initial });
    mounted = withClient(createElement(SyncCard));
    await waitForConsole(initialText);
    await flushUntil(() => mocks.roundCompleteHandlers.length === 3); // the connection card, the sync card and the encrypted account
    const statusCalls = mocks.status.mock.calls.length;

    seedLoggedIn({ lastSuccessAt: completed });
    fireRoundComplete();

    await waitForConsole(completedText);
    expect(mocks.status.mock.calls.length).toBeGreaterThan(statusCalls);
    expect(document.body.textContent).not.toContain(initialText);
  });

  it("waits for a slow manual round instead of refreshing after a fixed delay", async () => {
    vi.useFakeTimers();
    const initial = "2026-01-02T03:04:00.000Z";
    const completed = "2026-01-02T04:05:00.000Z";
    const initialText = `Last sync: ${formatTime(Date.parse(initial))}.`;
    const completedText = `Last sync: ${formatTime(Date.parse(completed))}.`;
    seedLoggedIn({ lastSuccessAt: initial });
    mounted = withClient(createElement(SyncCard));
    await waitForConsole(initialText);
    await flushUntil(() => mocks.roundCompleteHandlers.length === 3); // the connection card, the sync card and the encrypted account

    const syncButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Sync now")) as HTMLButtonElement;
    click(syncButton);
    await flushUntil(() => mocks.wake.mock.calls.length === 1);
    const statusCalls = mocks.status.mock.calls.length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    expect(mocks.status.mock.calls.length).toBe(statusCalls);
    expect(document.body.textContent).toContain(initialText);

    seedLoggedIn({ lastSuccessAt: completed });
    fireRoundComplete();
    await waitForConsole(completedText);
    expect(document.body.textContent).not.toContain(initialText);
  });

  it("explains content-type opt-out and per-transcript cloud deletion", async () => {
    seedLoggedIn();
    mounted = withClient(createElement(SyncCard));
    await waitForConsole();

    expect(document.body.textContent).toContain(
      "Turning off a content type keeps existing server copies; turning off sync for a single recording deletes its server copy and keeps the local one.",
    );
  });
});

describe("Desktop sync comparison while the card is not on screen", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const card = (visible: boolean) => createElement(QueryClientProvider, { client }, createElement(SyncCard, { visible }));

  it("defers comparison and card reloads while hidden and refreshes once when shown again", async () => {
    seedLoggedIn();
    mounted = mount(card(false));
    await flushUntil(() => mocks.roundCompleteHandlers.length === 3);
    await flushUntil(() => client.isFetching() === 0);
    await flush();
    await flush();
    const statusReads = mocks.status.mock.calls.length;
    const linkReads = mocks.linkGet.mock.calls.length;
    const optInReads = mocks.kindOptInGet.mock.calls.length;
    fireRoundComplete();
    fireRoundComplete();
    await flush();
    expect(mocks.compare).not.toHaveBeenCalled();
    // DesktopLinkCard and DesktopSyncConsole defer their reloads while hidden; only EncryptionCard's shared store reads.
    expect(mocks.linkGet.mock.calls.length).toBe(linkReads);
    expect(mocks.kindOptInGet.mock.calls.length).toBe(optInReads);
    expect(mocks.status.mock.calls.length).toBe(statusReads + 2);

    act(() => mounted!.root.render(card(true)));
    await flush();
    expect(mocks.compare).toHaveBeenCalledTimes(1);
    expect(mocks.linkGet.mock.calls.length).toBe(linkReads + 1);
    expect(mocks.kindOptInGet.mock.calls.length).toBe(optInReads + 1);
    fireRoundComplete();
    await flush();
    expect(mocks.compare).toHaveBeenCalledTimes(2);

    // Nothing changed while it was hidden, so showing it again needs no new comparison or reload.
    const linkAfter = mocks.linkGet.mock.calls.length;
    const optInAfter = mocks.kindOptInGet.mock.calls.length;
    act(() => mounted!.root.render(card(false)));
    act(() => mounted!.root.render(card(true)));
    await flush();
    expect(mocks.compare).toHaveBeenCalledTimes(2);
    expect(mocks.linkGet.mock.calls.length).toBe(linkAfter);
    expect(mocks.kindOptInGet.mock.calls.length).toBe(optInAfter);
  });

  it("finishes a sync started before the card was hidden", async () => {
    seedLoggedIn();
    mounted = mount(card(true));
    await waitForConsole();
    const sync = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Sync now")!;
    click(sync);
    await flush();
    act(() => mounted!.root.render(card(false)));
    fireRoundComplete();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast.mock.calls[0][0]).toBe("success");
  });
});
