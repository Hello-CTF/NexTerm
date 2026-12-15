/** @vitest-environment jsdom */
// Desktop account sync console: per-row compare data comes from the sync_compare IPC (decided Go-side),
// loads once on mount, "Refresh compare" refetches and reflects the latest rows, failures surface as-is and can be retried,
// collect warnings and cloud object counts render with the result.
import { createElement } from "react";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, flushUntil, mount, type MountedView } from "./features/reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    status: vi.fn(),
    linkGet: vi.fn(),
    kindOptInGet: vi.fn(),
    kindOptInSet: vi.fn(),
    wake: vi.fn(),
    compare: vi.fn(),
    me: vi.fn(),
    adminUsers: vi.fn(),
    devices: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    syncApi: {
      ...actual.syncApi,
      status: mocks.status,
      linkGet: mocks.linkGet,
      kindOptInGet: mocks.kindOptInGet,
      kindOptInSet: mocks.kindOptInSet,
      wake: mocks.wake,
    },
  };
});

vi.mock("../ipc/remoteApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/remoteApi")>();
  return {
    ...actual,
    syncCompareApi: { compare: mocks.compare },
    remoteAccountApi: {
      ...actual.remoteAccountApi,
      me: mocks.me,
      adminUsers: mocks.adminUsers,
      devices: mocks.devices,
    },
  };
});

import { SyncCard } from "../features/settings/SyncCard";
import { useUi } from "../app/store";
import { applyLocale } from "../i18n";
import enUi from "../i18n/locales/en/ui.json";

// English plural forms come from the en catalog, which the shared test setup does not load.
beforeAll(() => applyLocale("en", enUi as Parameters<typeof applyLocale>[1], {}));
afterAll(() => applyLocale("en", {}, {}));

let mounted: MountedView | undefined;

function mountSyncCard(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(SyncCard)));
}

function text(): string {
  return mounted?.container.textContent ?? "";
}

const FIRST_ROWS = [
  { id: "a1", kind: "asset", name: "web-01", state: "same" },
  { id: "g1", kind: "group", name: "Production environment", state: "local-only" },
];

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  window.localStorage.clear();
  useUi.setState({ pushToast: mocks.toast });
  mocks.status.mockResolvedValue({
    configured: true, loggedIn: true, username: "alice", userId: "u-alice",
    head: "head-1", seq: 7, verifiedAt: 1700000000000, lastError: "",
  });
  mocks.linkGet.mockResolvedValue({
    url: "https://sync.example.com", username: "alice", insecure: false,
    hasPassword: true, verifiedAt: 1700000000000, lastError: "",
  });
  mocks.kindOptInGet.mockResolvedValue({ knownHost: true, aiProfile: true, aiPermission: true, aiGrant: true, preferences: true, stateRules: true, skills: true, memory: true, cron: true });
  mocks.kindOptInSet.mockResolvedValue({ knownHost: true, aiProfile: true, aiPermission: true, aiGrant: true, preferences: true, stateRules: true, skills: true, memory: true, cron: true });
  mocks.wake.mockResolvedValue(undefined);
  mocks.me.mockRejectedValue({ code: "not_found", message: "Unavailable" });
  mocks.adminUsers.mockRejectedValue({ code: "forbidden", message: "Super administrator access required" });
  mocks.devices.mockResolvedValue({ devices: [] });
  mocks.compare.mockResolvedValue({ rows: FIRST_ROWS, remote: 2, warnings: [] });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("desktop sync console row-by-row comparison", () => {
  it("puts the account (connection and logout) first and sync right after it", async () => {
    mounted = mountSyncCard();
    await flushUntil(() => text().includes("1 difference"));
    const titles = [...mounted.container.querySelectorAll(".nx-card-title")].map((el) => el.textContent ?? "");
    expect(titles[0]).toBe("Server account");
    expect(titles.indexOf("Account sync")).toBe(1);
    expect(text()).toContain('Terminal recordings are not synced by default; turn them on individually in "Terminal history"');
  });

  it("loads the comparison on mount and renders the summary, cloud object count, and row badges", async () => {
    mounted = mountSyncCard();
    await flushUntil(() => mocks.compare.mock.calls.length > 0 && text().includes("1 difference"));
    expect(mocks.compare).toHaveBeenCalledTimes(1);
    expect(text()).toContain("2 items on the server");
    expect(text()).toMatch(/Assets 1 · Group 1 — 1 difference(?!s)/);

    clickButton(mounted.container, "Comparison details");
    await flushUntil(() => text().includes("Production environment"));
    expect(text()).not.toContain("web-01");
    expect(text()).not.toContain("In sync");
    expect(text()).toContain("This machine only");
  });

  it("refreshes the comparison and renders the latest rows", async () => {
    mounted = mountSyncCard();
    await flushUntil(() => text().includes("1 difference"));
    mocks.compare.mockResolvedValue({
      rows: [{ id: "s1", kind: "snippet", name: "部署片段", state: "remote-newer", updatedAtRemote: 300 }],
      remote: 3,
      warnings: [],
    });
    clickButton(mounted.container, "Refresh comparison");
    await flushUntil(() => mocks.compare.mock.calls.length >= 2 && text().includes("3 items on the server"));
    clickButton(mounted.container, "Comparison details");
    await flushUntil(() => text().includes("部署片段"));
    expect(text()).toContain("Server is newer");
    expect(text()).not.toContain("web-01");
  });

  it("shows comparison failures as-is and recovers after retry", async () => {
    mocks.compare.mockRejectedValueOnce({ code: "disconnected", message: "Cannot reach the remote sync service" });
    mounted = mountSyncCard();
    await flushUntil(() => text().includes("Failed to read for comparison"));
    expect(text()).toContain("Cannot reach the remote sync service");

    mocks.compare.mockResolvedValue({ rows: FIRST_ROWS, remote: 2, warnings: [] });
    clickButton(mounted.container, "Retry");
    await flushUntil(() => text().includes("1 difference"));
    expect(text()).not.toContain("Failed to read for comparison");
    expect(mocks.compare.mock.calls.length).toBe(2);
  });

  it("renders collection warnings individually", async () => {
    mocks.compare.mockResolvedValue({
      rows: FIRST_ROWS,
      remote: 2,
      warnings: ["Credential abc decryption failed; skipped for this sync: credential vault is locked"],
    });
    mounted = mountSyncCard();
    await flushUntil(() => text().includes("Credential abc decryption failed"));
  });

  it("renders an undecryptable row when a cloud object cannot be opened", async () => {
    mocks.compare.mockResolvedValue({
      rows: [{ id: "u1", kind: "", name: "u1", state: "remote-undecryptable" }],
      remote: 1,
      warnings: [],
    });
    mounted = mountSyncCard();
    await flushUntil(() => text().includes("1 difference"));
    clickButton(mounted.container, "Comparison details");
    await flushUntil(() => text().includes("Cannot decrypt"));
  });
});
