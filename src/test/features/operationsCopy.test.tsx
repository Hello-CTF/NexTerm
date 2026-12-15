/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { EditorView } from "@codemirror/view";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  click,
  clickButton,
  flushUntil,
  mount,
  setInputValue,
  waitFor,
  type MountedView,
} from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    ps: vi.fn(),
    images: vi.fn(),
    action: vi.fn(),
    imagePull: vi.fn(),
    logsAttach: vi.fn(),
    schemas: vi.fn(),
    tables: vi.fn(),
    query: vi.fn(),
    redisScan: vi.fn(),
    env: vi.fn(),
    list: vi.fn(),
    create: vi.fn(),
    auditQuery: vi.fn(),
    ask: vi.fn(),
    toast: vi.fn(),
  };
});
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    dockerApi: {
      ps: mocks.ps,
      images: mocks.images,
      inspect: vi.fn(),
      stats: vi.fn(),
      containerListDir: vi.fn(),
      action: mocks.action,
      imageRemove: vi.fn(),
      imagePull: mocks.imagePull,
      logsAttach: mocks.logsAttach,
      execAttach: vi.fn(),
    },
    dbApi: {
      schemas: mocks.schemas,
      tables: mocks.tables,
      query: mocks.query,
      columns: vi.fn(),
      redisScan: mocks.redisScan,
      redisInspect: vi.fn(),
      redisCommand: vi.fn(),
      redisSetTtl: vi.fn(),
    },
    forwardApi: {
      env: mocks.env,
      list: mocks.list,
      create: mocks.create,
      createSocks: vi.fn(),
      remove: vi.fn(),
    },
    assetApi: { auditQuery: mocks.auditQuery },
    terminalApi: { closeTab: vi.fn() },
    sessionApi: {},
    vaultApi: {},
  };
});
vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    createBinaryChannel: vi.fn(),
    disposeChannel: vi.fn(),
    onChannelReopen: vi.fn(() => () => undefined),
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});

import { DockerPanel } from "../../features/docker/DockerPanel";
import { DbPanel } from "../../features/db/DbPanel";
import { ForwardPanel } from "../../features/forward/ForwardPanel";
import { AuditView } from "../../features/settings/AuditView";
import { useUi } from "../../app/store";
import type { ContainerSummary } from "../../ipc/commands";

const containerA: ContainerSummary = {
  id: "aaaa11112222",
  name: "web",
  image: "nginx:1.25",
  state: "running",
  status: "Up 2 hours",
  ports: "80/tcp",
  composeProject: null,
};
const containerB: ContainerSummary = {
  id: "bbbb33334444",
  name: "worker",
  image: "redis:7",
  state: "exited",
  status: "Exited (0) 1 hour ago",
  ports: "",
  composeProject: null,
};

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
  mocks.ps.mockResolvedValue([containerA, containerB]);
  mocks.images.mockResolvedValue([]);
  mocks.action.mockResolvedValue(undefined);
  mocks.imagePull.mockResolvedValue("");
  mocks.logsAttach.mockRejectedValue(new Error("daemon unavailable"));
  mocks.schemas.mockResolvedValue(["mydb"]);
  mocks.tables.mockResolvedValue([]);
  mocks.query.mockResolvedValue({
    columns: [],
    rows: [],
    rowsAffected: 3,
    durationMs: 1,
    truncated: false,
    error: null,
  });
  mocks.redisScan.mockResolvedValue([0, []]);
  mocks.env.mockResolvedValue({ listenHost: "127.0.0.1" });
  mocks.list.mockResolvedValue([
    {
      id: "f1",
      sessionId: "s",
      listenPort: 13306,
      targetHost: "10.0.0.8",
      targetPort: 3306,
      kind: "local",
      createdAt: 1,
    },
    {
      id: "f2",
      sessionId: "s",
      listenPort: 1080,
      targetHost: null,
      targetPort: null,
      kind: "socks",
      createdAt: 2,
    },
  ]);
  mocks.create.mockResolvedValue({ id: "f3", kind: "local" });
  mocks.auditQuery.mockResolvedValue([]);
  mocks.ask.mockResolvedValue(true);
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function text(): string {
  return mounted?.container.textContent ?? "";
}

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

describe("DockerPanel copy", () => {
  it("uses Chinese actions in container operation toasts and full-width colons on failure", async () => {
    mounted = withClient(createElement(DockerPanel, { sessionId: "s1", visible: true }));
    await flushUntil(() => text().includes("web"));

    click(mounted.container.querySelector('button[title="重启"]')!);
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("success", "已重启容器 web"),
    );

    mocks.action.mockRejectedValueOnce(new Error("daemon unavailable"));
    click(mounted.container.querySelector('button[title="停止"]')!);
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("error", "停止容器 web 失败：daemon unavailable。请刷新列表后重试。"),
    );
  });

  it("localizes status badges while preserving the original Docker status beside them", async () => {
    mounted = withClient(createElement(DockerPanel, { sessionId: "s1", visible: true }));
    await flushUntil(() => text().includes("worker"));
    expect(text()).toContain("Running");
    expect(text()).toContain("Stopped");
    expect(text()).toContain("Up 2 hours");
    expect(text()).toContain("Exited (0) 1 hour ago");
    expect(text()).not.toContain("exit 0 · 已停止");
  });

  it("states the actual refresh cadence in the toolbar and uses the same empty-state style for images and containers", async () => {
    mounted = withClient(createElement(DockerPanel, { sessionId: "s1", visible: true }));
    await flushUntil(() => text().includes("Auto refresh"));
    expect(text()).not.toContain("容器 5s · 镜像与主机概览 30s 自动刷新");
    const select = mounted.container.querySelector<HTMLElement>('button[aria-label="自动刷新间隔"]');
    expect(select).not.toBeNull();
    expect(select!.textContent).toContain("30 秒");
    const segment = [...mounted.container.querySelectorAll(".nx-segment-item")].find((b) =>
      b.textContent?.includes("Images"),
    );
    click(segment!);
    await flushUntil(() => text().includes("No images on this host"));
    expect(text()).not.toContain("本机没有镜像");
  });

  it("uses complete sentences for image pull feedback and a full-width colon on failure", async () => {
    mounted = withClient(createElement(DockerPanel, { sessionId: "s1", visible: true }));
    await flushUntil(() => text().includes("web"));
    const input = mounted.container.querySelector<HTMLInputElement>('[aria-label="拉取镜像名称"]')!;
    setInputValue(input, "nginx:alpine");
    clickButton(mounted.container, "Pull");
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("info", "正在拉取 nginx:alpine（最长 10 分钟）…"),
    );
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("success", "nginx:alpine 拉取完成"),
    );

    setInputValue(input, "redis:7");
    mocks.imagePull.mockRejectedValueOnce(new Error("registry timeout"));
    clickButton(mounted.container, "Pull");
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("error", "拉取失败：registry timeout"),
    );
  });

  it("localizes log attach failures and uses a full-width colon", async () => {
    mounted = withClient(createElement(DockerPanel, { sessionId: "s1", visible: true }));
    await flushUntil(() => text().includes("web"));
    click(mounted.container.querySelector('button[title="查看日志"]')!);
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("error", "未能读取日志：daemon unavailable"),
    );
  });
});

describe("DbPanel copy", () => {
  it("standardizes SQL execution terminology as run", async () => {
    mounted = mount(createElement(DbPanel, { connId: "c1", kind: "mysql" }));
    await flushUntil(() => text().includes("mydb"));
    expect(text()).toContain("输入 SQL");
    const run = mounted.container.querySelector<HTMLButtonElement>(
      'button[title="运行光标所在的语句，或只运行选中部分（一次只执行一条语句）"]',
    );
    expect(run).not.toBeNull();
    const view = EditorView.findFromDOM(mounted.container.querySelector<HTMLElement>(".cm-editor")!)!;
    act(() => {
      view.dispatch({ changes: { from: 0, insert: "UPDATE t SET x = 1;" } });
    });
    expect(run!.textContent).toContain("Run");
    click(run!);
    await flushUntil(() => text().includes("Run succeeded"));
    expect(text()).toContain("3 行受影响");
    expect(text()).not.toContain("执行成功");
  });

  it("describes actual Redis console behavior without internal section references", async () => {
    mounted = mount(createElement(DbPanel, { connId: "c1", kind: "redis" }));
    await flushUntil(() => !text().includes("Loading key list…"));
    const bar = [...mounted.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Console"),
    );
    if (!bar) throw new Error("console collapse bar not found");
    click(bar);
    await flushUntil(() => text().includes("Console · uses the Redis command protocol; SQL is not supported"));
    expect(text()).toContain("Console · uses the Redis command protocol; SQL is not supported");
    expect(text()).toContain("Dangerous commands require confirmation before running; other commands run directly");
    expect(text()).not.toContain("§");
    expect(text()).not.toContain("M3");
  });
});

describe("ForwardPanel copy", () => {
  it("uses matching forward type badges and form button labels", async () => {
    mounted = withClient(createElement(ForwardPanel, { sessionId: "s" }));
    await flushUntil(() => text().includes("10.0.0.8"));
    expect(text()).toContain("Local forwarding");
    expect(text()).toContain("SOCKS5 proxy");
    expect(text()).not.toContain("本地静态");
  });

  it("states localhost-only access in the successful local-listen toast", async () => {
    mounted = withClient(createElement(ForwardPanel, { sessionId: "s" }));
    await flushUntil(() => text().includes("10.0.0.8"));
    clickButton(mounted.container, "Create");
    await waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith(
        "success",
        "转发已就绪 → 127.0.0.1:13306（仅本机可访问）",
      ),
    );
  });
});

describe("AuditView copy", () => {
  it("states only sources and conditional exit-code display without promising completeness or citing internal sections", async () => {
    mocks.auditQuery.mockResolvedValue([
      {
        id: 1,
        ts: 1,
        sessionId: "s1",
        assetId: null,
        source: "user",
        kind: "exec",
        payload: { cmd: "ls" },
        exitCode: 0,
        durationMs: 12,
      },
      {
        id: 2,
        ts: 2,
        sessionId: null,
        assetId: null,
        source: "ai",
        kind: "file.write",
        payload: { path: "/tmp/x" },
        exitCode: null,
        durationMs: null,
      },
    ]);
    mounted = mount(createElement(AuditView));
    await flushUntil(() => text().includes("✓ 0"));
    expect(text()).toContain("Records session commands, AI actions, file writes and device online/offline events, with source, exit code and duration.");
    expect(text()).not.toContain("齐全");
    expect(text()).not.toContain("可导出");
    expect(text()).not.toContain("§");
    const rows = [...mounted.container.querySelectorAll("tbody tr")];
    expect(rows[0].textContent).toContain("✓ 0");
    expect(rows[1].textContent).toContain("—");
  });
});
