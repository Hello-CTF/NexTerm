/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { chooseSelectOption, clickButton, setInputValue, flush, flushUntil as flushUntilBase, mount, type MountedView } from "./features/reactTestUtils";
import type { AuditTimelineItem, AuditTimelinePage } from "../ipc/auditTimelineApi";
import { AuditView } from "../features/settings/AuditView";
import { useAuth } from "../features/auth/store";

async function flushUntil(predicate: () => boolean, maxTicks = 60): Promise<void> {
  await flush();
  await flushUntilBase(predicate, maxTicks);
  await flush();
}

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    page: vi.fn(),
    auditQuery: vi.fn(),
    auditCount: vi.fn(),
    assetList: vi.fn(),
    saveBrowserBlob: vi.fn(),
    pushToast: vi.fn(),
  };
});

vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    assetApi: { auditQuery: mocks.auditQuery, auditCount: mocks.auditCount, list: mocks.assetList },
  };
});
vi.mock("../ipc/fleetApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/fleetApi")>();
  return { ...actual, fleetApi: { ...actual.fleetApi, devices: vi.fn().mockResolvedValue({ devices: [] }) } };
});
vi.mock("../ipc/auditTimelineApi", () => ({ auditTimelineApi: { page: mocks.page } }));
vi.mock("../ipc/webFiles", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/webFiles")>();
  return { ...actual, saveBrowserBlob: mocks.saveBrowserBlob };
});

function item(stream: AuditTimelineItem["stream"], id: number, over: Partial<AuditTimelineItem> = {}): AuditTimelineItem {
  return {
    stream,
    id,
    ts: 1700000000000 + id * 1000,
    origin: stream === "device" ? "device" : "user",
    source: "user",
    kind: stream === "command" ? "command" : stream === "device" ? "device_online" : "file_write",
    assetId: "a-1",
    sessionId: null,
    command: stream === "command" ? `cmd-${id}` : null,
    payload: {},
    exitCode: null,
    durationMs: null,
    ...over,
  };
}

const FIRST: AuditTimelinePage = {
  items: [item("audit", 1), item("command", 2, { exitCode: 0, durationMs: 5 }), item("device", 3)],
  nextCursor: { ts: 1700000003000, stream: "device", id: 3 },
};

// Export is one menu; its items render in the menu layer outside the view.
async function exportAs(container: ParentNode, label: "Export CSV" | "Export JSON"): Promise<void> {
  clickButton(container, "Export");
  await flush();
  const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')].find((b) => b.textContent === label);
  if (!item) throw new Error(`Menu item not found: ${label}`);
  await act(async () => {
    item.click();
  });
}

let mounted: MountedView | undefined;
const rows = () => [...mounted!.container.querySelectorAll("tbody tr")];
const text = () => mounted!.container.textContent ?? "";

async function openTimeline() {
  mounted = mount(createElement(AuditView));
  await flush();
  clickButton(mounted.container, "Timeline");
  await flushUntil(() => mocks.page.mock.calls.length > 0 && rows().length > 0);
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.auditCount.mockResolvedValue({ total: 0 });
  mocks.auditQuery.mockResolvedValue([]);
  mocks.assetList.mockResolvedValue([{ id: "a-1", name: "web-01" }]);
  mocks.page.mockResolvedValue(FIRST);
  useAuth.setState({ user: null });
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  await flush();
});

describe("AuditTimelineView", () => {
  it("opens from the audit tab and renders all three streams", async () => {
    await openTimeline();
    expect(mocks.page).toHaveBeenCalledWith({ limit: 100 });
    expect(rows()).toHaveLength(3);
    expect(text()).toContain("cmd-2");
    expect(text()).toContain("Device online");
    expect(text()).toContain("web-01");
  });

  it("passes nextCursor back when loading more", async () => {
    await openTimeline();
    mocks.page.mockResolvedValueOnce({ items: [item("command", 4)], nextCursor: null });
    clickButton(mounted!.container, "Load more");
    await flushUntil(() => rows().length === 4);
    expect(mocks.page).toHaveBeenLastCalledWith({ limit: 100, cursor: FIRST.nextCursor });
    expect(text()).toContain("All loaded");
  });

  it("resets the list and sends origins when the source filter changes", async () => {
    await openTimeline();
    mocks.page.mockResolvedValueOnce({ items: [item("audit", 9, { origin: "ai" })], nextCursor: null });
    clickButton(mounted!.container, "AI");
    await flushUntil(() => rows().length === 1);
    expect(mocks.page).toHaveBeenLastCalledWith({ origins: ["ai"], limit: 100 });
  });

  it("filters by host with assetId", async () => {
    await openTimeline();
    chooseSelectOption(mounted!.container, "Filter by host", "web-01");
    await flushUntil(() => mocks.page.mock.calls.some(([r]) => (r as { assetId?: string }).assetId === "a-1"));
    expect(mocks.page).toHaveBeenLastCalledWith({ assetId: "a-1", limit: 100 });
  });

  it("exports CSV through saveBrowserBlob and warns visibly when truncated", async () => {
    mocks.saveBrowserBlob.mockResolvedValue(true);
    const big = (start: number): AuditTimelinePage => ({
      items: Array.from({ length: 500 }, (_, i) => item("command", start + i)),
      nextCursor: { ts: 1, stream: "command", id: start + 500 },
    });
    mocks.page.mockImplementation(async (r: { cursor?: { id: number }; limit: number }) =>
      r.limit === 500 ? big(r.cursor?.id ?? 1) : FIRST,
    );
    await openTimeline();
    await exportAs(mounted!.container, "Export CSV");
    await flushUntil(() => mocks.saveBrowserBlob.mock.calls.length > 0 && text().includes("Only the latest 10000 are exported"));
    const [name, blob] = mocks.saveBrowserBlob.mock.calls[0] as [string, Blob];
    expect(name).toMatch(/^nexterm-audit-timeline-.+\.csv$/);
    expect(blob.size).toBeGreaterThan(0);
    expect(text()).toContain("narrow the time range or filters");
  });

  it("keeps the relative time window fixed while loading more pages", async () => {
    const now = vi.spyOn(Date, "now").mockReturnValue(1_800_000_000_000);
    try {
      await openTimeline();
      clickButton(mounted!.container, "24 hours");
      await flushUntil(() => mocks.page.mock.calls.some(([r]) => (r as { from?: number }).from !== undefined));
      const first = mocks.page.mock.calls.at(-1)![0] as { from: number };
      await flushUntil(() => rows().length > 0);
      now.mockReturnValue(1_800_000_000_000 + 3_600_000);
      mocks.page.mockResolvedValueOnce({ items: [item("command", 4)], nextCursor: null });
      clickButton(mounted!.container, "Load more");
      await flushUntil(() => rows().length === 4);
      const second = mocks.page.mock.calls.at(-1)![0] as { from: number; cursor?: unknown };
      expect(second.from).toBe(first.from);
      expect(second.cursor).toEqual(FIRST.nextCursor);
    } finally {
      now.mockRestore();
    }
  });

  it("shows the date inputs only for a custom range and sends the chosen days", async () => {
    await openTimeline();
    const dateInput = () => mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Start date"]');
    expect(dateInput()).toBeNull();
    clickButton(mounted!.container, "Custom");
    await flushUntil(() => dateInput() !== null);
    setInputValue(dateInput()!, "2026-03-01");
    await flushUntil(() => mocks.page.mock.calls.some(([r]) => (r as { from?: number }).from === new Date(2026, 2, 1).getTime()));
    clickButton(mounted!.container, "7 days");
    await flushUntil(() => dateInput() === null);
  });

  it("explains that AI-initiated terminal commands show as user", async () => {
    await openTimeline();
    expect(text()).toContain("Terminal commands started by AI show as User because the command log has no AI source mark");
  });

  it("warns that exports may contain sensitive command text", async () => {
    await openTimeline();
    expect(text()).toContain("The exported file may contain sensitive content from command lines");
  });

  it("describes the record scope by mode and login state", async () => {
    await openTimeline();
    expect(text()).toContain("Showing all records on this server");
    expect(text()).toContain("The timeline merges audit, command and device online/offline records");
    await act(async () => {
      useAuth.setState({ user: { id: "u1", username: "alice" } as never });
    });
    await flush();
    expect(text()).toContain("Shows only records under your account");
    expect(text()).not.toContain("Showing all records on this server");
  });

  it("keeps the audit tab working", async () => {
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    expect(mocks.auditQuery).toHaveBeenCalledWith({ source: undefined, limit: 100, offset: 0 });
    expect(mocks.page).not.toHaveBeenCalled();
  });
});
