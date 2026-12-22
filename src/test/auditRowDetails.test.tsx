/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, clickButton, flush, flushUntil as flushUntilBase, mount, type MountedView } from "./features/reactTestUtils";
import { AuditView } from "../features/settings/AuditView";
import { useAuth } from "../features/auth/store";

async function flushUntil(predicate: () => boolean, maxTicks = 60): Promise<void> {
  await flush();
  await flushUntilBase(predicate, maxTicks);
  await flush();
}

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return { auditQuery: vi.fn(), auditCount: vi.fn(), commandQuery: vi.fn(), commandCount: vi.fn(), assetList: vi.fn(), copyText: vi.fn() };
});

vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      auditQuery: mocks.auditQuery,
      auditCount: mocks.auditCount,
      commandQuery: mocks.commandQuery,
      commandCount: mocks.commandCount,
      list: mocks.assetList,
    },
  };
});
vi.mock("../ui/clipboard", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ui/clipboard")>();
  return { ...actual, copyText: mocks.copyText };
});

const EXEC = {
  id: 7,
  ts: 1700000000000,
  sessionId: "sess-1234567890abcdef",
  assetId: "a-1",
  source: "ai",
  kind: "exec",
  payload: { tool: "run_command", args: { command: "uptime" }, run_id: "r-9" },
  exitCode: 0,
  durationMs: 15,
};

let mounted: MountedView | undefined;
const rows = () => [...mounted!.container.querySelectorAll("tbody tr")];

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useAuth.setState({ user: null });
  mocks.assetList.mockResolvedValue([{ id: "a-1", name: "web-01", deletedAt: null }]);
  mocks.auditCount.mockResolvedValue({ total: 1 });
  mocks.auditQuery.mockResolvedValue([EXEC]);
  mocks.commandCount.mockResolvedValue({ total: 1 });
  mocks.copyText.mockResolvedValue(undefined);
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  await flush();
});

describe("audit rows", () => {
  it("labels the kind, summarizes the run on one line and merges exit code and duration", async () => {
    mounted = mount(createElement(AuditView));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("web-01"));
    const cells = rows()[0].querySelectorAll("td");
    expect(cells[2].textContent).toBe("Command run");
    expect(cells[2].getAttribute("title")).toBe("Command run (exec)");
    expect(cells[3].textContent).toBe("web-01 · run_command uptime");
    expect(cells[4].textContent).toBe("✓ 0 · 15ms");
    expect(mounted.container.textContent).not.toContain("r-9");
  });

  it("expands a row into a detail grid, copies the record and collapses again", async () => {
    mounted = mount(createElement(AuditView));
    await flushUntil(() => rows().length === 1);
    const toggle = mounted.container.querySelector<HTMLButtonElement>("tbody button[aria-expanded]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    click(toggle);
    await flush();
    expect(rows()).toHaveLength(2);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const detail = rows()[1].querySelector("td")!;
    expect(detail.colSpan).toBe(5);
    const text = detail.textContent ?? "";
    expect(text).toContain("sess-1234567890abcdef");
    expect(text).toContain("web-01 (a-1)");
    expect(text).toContain("r-9");

    clickButton(detail, "Copy JSON");
    await flushUntil(() => mocks.copyText.mock.calls.length > 0);
    expect(JSON.parse(mocks.copyText.mock.calls[0][0] as string)).toMatchObject({ id: 7, kind: "exec", payload: { run_id: "r-9" } });
    expect(rows()).toHaveLength(2);

    click(rows()[0].querySelectorAll("td")[3]);
    await flush();
    expect(rows()).toHaveLength(1);
  });

  it("switches to cards before the table's fixed columns squeeze the details column", async () => {
    const width = (w: number) =>
      vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
        x: 0, y: 0, top: 0, left: 0, right: w, bottom: 600, width: w, height: 600, toJSON: () => ({}),
      } as DOMRect);
    let spy = width(780);
    try {
      mounted = mount(createElement(AuditView));
      await flushUntil(() => mounted!.container.querySelector('[data-testid="audit-cards"] li') !== null);
      expect(mounted.container.querySelector("table")).toBeNull();
      mounted.unmount();
      spy.mockRestore();
      spy = width(1000);
      mounted = mount(createElement(AuditView));
      await flushUntil(() => rows().length === 1);
      expect(mounted.container.querySelector('[data-testid="audit-cards"]')).toBeNull();
    } finally {
      spy.mockRestore();
    }
  });

  it("names the signed-in user's own commands and shortens other ids", async () => {
    useAuth.setState({ user: { id: "u-self", username: "alice", display_name: "", role: "superadmin" } as never });
    mocks.commandQuery.mockResolvedValue([
      { id: 1, sessionId: "s-1", tabId: "t", assetId: "a-1", userId: "u-self", command: "ls", source: "terminal", exitCode: 0, startedAt: 1000, finishedAt: 1200 },
      { id: 2, sessionId: "s-2", tabId: "t", assetId: "a-1", userId: "0123456789abcdef", command: "pwd", source: "terminal", exitCode: null, startedAt: 0, finishedAt: 1300 },
    ]);
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    clickButton(mounted.container, "Commands");
    await flushUntil(() => rows().length === 2);
    const [own, other] = rows().map((r) => r.querySelectorAll("td")[2]);
    expect(own.textContent).toBe("alice (you)");
    expect(other.textContent).toBe("01234567…");
    expect(other.getAttribute("title")).toBe("0123456789abcdef");
    expect(rows()[0].querySelectorAll("td")[6].textContent).toBe("✓ 0 · 200ms");
  });
});
