/** @vitest-environment jsdom */
// FLEET149 interaction tests: role differences (super admin sees owner / edits enrollment URLs, regular users read-only),
// one-time enrollment code issuance and install command, revoke confirmation, desired/actual autostart (offline semantics), metrics display,
// device://status online/offline events flip the online state in real time.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, deferred, flush, flushUntil as flushUntilRaw, mount, mountWithClient, setInputValue, chooseSelectOption, type MountedView } from "./reactTestUtils";

async function flushUntil(predicate: () => boolean): Promise<void> {
  if (predicate()) {
    await flush();
    return;
  }
  await flushUntilRaw(predicate);
}

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    fetch: vi.fn(),
    ask: vi.fn(),
    listenEvent: vi.fn(),
    deviceStatusHandlers: [] as ((payload: unknown) => void)[],
  };
});

// Alert polling has its own tests; here it must not add requests to the counts under test.
vi.mock("../../ipc/fleetAlertsApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/fleetAlertsApi")>()),
  fleetAlertsClient: () => ({ list: () => Promise.resolve({ active: [], events: [] }) }),
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));
vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  listenEvent: mocks.listenEvent,
}));
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: ({ count }: { count: number }) => ({
    getVirtualItems: () =>
      Array.from({ length: Math.min(count, 8) }, (_, index) => ({
        index,
        start: index * 164,
        size: 152,
        key: index,
      })),
    getTotalSize: () => count * 164,
    measureElement: () => {},
  }),
}));

import { DevicesView } from "../../features/fleet/DevicesView";
import { MetricsPanel } from "../../features/fleet/MetricsPanel";
import { MetricTrendChart, metricsGapThreshold } from "../../features/fleet/MetricsTrend";
import { formatBytes, formatTime } from "../../features/fleet/format";
import { useAuth } from "../../features/auth/store";

const NOW = Date.now();

function buttonByText(root: ParentNode | null | undefined, text: string): HTMLButtonElement | undefined {
  return [...(root?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === text);
}

async function expandDetails(card: Element | null | undefined): Promise<void> {
  const toggle = buttonByText(card, "Details");
  if (!toggle) throw new Error("details toggle not found");
  if (toggle.getAttribute("aria-expanded") !== "true") click(toggle);
  // Expanding details also loads the metrics panel; let that settle inside act.
  await flush();
}

function pickMenuItem(card: Element | null | undefined, label: string): void {
  const more = card?.querySelector<HTMLButtonElement>('button[aria-label="More actions"]');
  if (!more) throw new Error("more button not found");
  click(more);
  const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(label));
  if (!item) throw new Error(`menu item ${label} not found`);
  click(item);
}

const SUPERADMIN = {
  id: "u-1",
  username: "root",
  display_name: "Root",
  role: "superadmin" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: false,
  created_at: 1,
  updated_at: 1,
  last_login_at: 1,
};

const PLAIN_USER = { ...SUPERADMIN, id: "u-2", username: "alice", role: "user" as const };

const AGENT_DEVICE = {
  id: "d-1",
  name: "web-01",
  kind: "agent",
  created_at: NOW - 86400_000,
  last_seen_at: NOW - 30_000,
  revoked_at: 0,
  owner: { id: "u-1", username: "alice" },
  agent: {
    platform: "linux",
    app_version: "0.2.2",
    desired_autostart: true,
    terminal_enabled: true,
    current_url: "https://nexterm.example.com",
    service_state: { installed: true, enabled: true, active: true, last_reconcile_at: NOW - 60_000 },
    last_seen_at: NOW - 30_000,
  },
};

const OFFLINE_DEVICE = {
  id: "d-2",
  name: "db-02",
  kind: "agent",
  created_at: NOW - 172800_000,
  last_seen_at: NOW - 3600_000,
  revoked_at: 0,
  owner: { id: "u-1", username: "alice" },
  agent: {
    platform: "windows",
    app_version: "0.2.2",
    desired_autostart: false,
    terminal_enabled: false,
    current_url: "",
    service_state: { installed: true, enabled: false, active: false, last_reconcile_at: NOW - 3600_000 },
    last_seen_at: NOW - 3600_000,
  },
};

const BROWSER_DEVICE = {
  id: "d-3",
  name: "browser-01",
  kind: "browser",
  created_at: NOW - 3600_000,
  last_seen_at: NOW - 60_000,
  revoked_at: 0,
};

const REVOKED_DEVICE = {
  ...AGENT_DEVICE,
  id: "d-4",
  name: "old-laptop",
  revoked_at: NOW - 3600_000,
};

const BASE_URLS = [{ url: "https://nexterm.example.com" }, { url: "http://10.0.0.8:8080", insecure: true }];

const METRICS_SAMPLES = [
  {
    ts: NOW - 60_000,
    cpu_pct: 12.5,
    mem_used: 8589934592,
    mem_total: 17179869184,
    disk_used: 107374182400,
    disk_total: 214748364800,
    uptime_s: 93784,
  },
];

interface MockResponse {
  ok: boolean;
  status: number;
  text: () => Promise<string>;
}

function jsonResponse(payload: unknown): MockResponse {
  return { ok: true, status: 200, text: async () => JSON.stringify(payload) };
}

function metricAt(ts: number, cpuPct: number) {
  return { ts, cpu_pct: cpuPct, mem_used: 100, mem_total: 200, disk_used: 300, disk_total: 400, uptime_s: 5000 };
}

interface RecordedCall {
  url: string;
  method: string;
  body?: unknown;
}

function route(
  handler: (url: string, method: string, body?: unknown) => { status?: number; payload: unknown },
): RecordedCall[] {
  const calls: RecordedCall[] = [];
  mocks.fetch.mockImplementation(async (url: string, init: RequestInit) => {
    const u = String(url);
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ url: u, method, ...(body === undefined ? {} : { body }) });
    const result = handler(u, method, body);
    const status = result.status ?? 200;
    return {
      ok: status < 400,
      status,
      text: async () => JSON.stringify(result.payload),
    };
  });
  vi.stubGlobal("fetch", mocks.fetch);
  return calls;
}

function fleetHandler(overrides?: {
  devices?: unknown;
  baseUrls?: unknown;
  metrics?: unknown;
  enrollCode?: unknown;
}) {
  return (url: string, method: string, body?: unknown): { status?: number; payload: unknown } => {
    if (url === "/fleet/devices" && method === "GET") {
      return { payload: overrides?.devices ?? { devices: [AGENT_DEVICE, OFFLINE_DEVICE, BROWSER_DEVICE, REVOKED_DEVICE] } };
    }
    if (url === "/fleet/base-urls" && method === "GET") {
      return { payload: overrides?.baseUrls ?? { base_urls: BASE_URLS } };
    }
    if (url === "/fleet/devices/d-1/metrics" && method === "GET") {
      return {
        payload: overrides?.metrics ?? {
          samples: METRICS_SAMPLES,
          latest: METRICS_SAMPLES[METRICS_SAMPLES.length - 1],
          windowStart: METRICS_SAMPLES[0].ts,
          windowEnd: NOW,
          sampleCount: METRICS_SAMPLES.length,
        },
      };
    }
    if (url === "/device/enroll-codes" && method === "POST") {
      return { payload: overrides?.enrollCode ?? { code: "fleet-code-1", expires_at: NOW + 900_000 } };
    }
    if (/\/revoke$/.test(url) && method === "POST") return { payload: { ok: true } };
    if (/\/autostart$/.test(url) && method === "POST") {
      const desired = Boolean((body as { desired?: boolean } | undefined)?.desired);
      return { payload: { ok: true, desired_autostart: desired } };
    }
    if (/\/terminal-access$/.test(url) && method === "POST") {
      const enabled = Boolean((body as { enabled?: boolean } | undefined)?.enabled);
      return { payload: { ok: true, terminal_enabled: enabled } };
    }
    if (url === "/fleet/base-urls" && method === "PUT") {
      return { payload: { base_urls: (overrides?.baseUrls as { base_urls: unknown[] } | undefined)?.base_urls ?? BASE_URLS } };
    }
    return { status: 404, payload: { error: { code: "not_found", message: url } } };
  };
}

let mounted: MountedView | undefined;

function mountMetrics(deviceId = "d-1", online = true): HTMLDivElement {
  mounted = mountWithClient(createElement(MetricsPanel, { deviceId, online }));
  return mounted.container;
}

function seedUser(user: typeof SUPERADMIN | typeof PLAIN_USER) {
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth: "on" },
    user,
    dek: null,
    gate: "ready",
    pendingRecoveryKey: null,
    error: null,
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.deviceStatusHandlers.length = 0;
  mocks.listenEvent.mockImplementation((event: string, handler: (payload: unknown) => void) => {
    if (event === "device://status") mocks.deviceStatusHandlers.push(handler);
    return Promise.resolve(() => {});
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

describe("Device management view - role differences", () => {
  it("does not label the tool's UI ownership as global", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    expect(document.querySelector(".nx-toolbar")?.textContent).toContain("Devices");
    expect(
      document.querySelector('.nx-toolbar span[title="Global panel: content does not change with the workspace"]'),
    ).toBeNull();
  });

  it("shows the owner badge and base URL editor to superadmins", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    expect(document.body.textContent).toContain("alice");
    expect(document.body.textContent).toContain("Enrollment address");
    const expand = [...document.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Expand to edit",
    );
    if (!expand) throw new Error("Expand to edit button not found");
    click(expand);
    await flushUntil(() => document.querySelector('input[aria-label="New enrollment address"]') !== null);
    expect(document.body.textContent).toContain("4 in total");
  });

  it("hides the owner badge and editor from regular users and keeps base URLs read-only", async () => {
    route(fleetHandler());
    seedUser(PLAIN_USER);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const expand = [...document.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Expand",
    );
    if (!expand) throw new Error("Expand button not found");
    click(expand);
    await flushUntil(() => document.body.textContent?.includes("Only a super administrator can change this.") ?? false);
    expect(document.querySelector('input[aria-label="New enrollment address"]')).toBeNull();
    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("web-01"));
    expect(card?.textContent).not.toContain("alice");
  });

  it("shows only the guide with zero buttons and no fleet requests when logged out, leaving login solely to the account card", async () => {
    const calls = route(fleetHandler());
    useAuth.setState({ user: null, gate: "ready", status: { initialized: true, registration_open: false, auth: "on" } });
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("Sign in to view and manage devices.") ?? false);

    expect(document.body.textContent).toContain("Sign in from the \"Account\" card under \"Settings > Account and sync\".");
    expect(mounted.container.querySelectorAll("button").length).toBe(0);
    expect(calls.filter((c) => c.url.startsWith("/fleet") || c.url.startsWith("/device"))).toHaveLength(0);
  });

  it("accurately reports disabled account features with no login link or fleet requests when auth=off", async () => {
    const calls = route(fleetHandler());
    useAuth.setState({ user: null, gate: "ready", status: { initialized: false, registration_open: false, auth: "off" } });
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("Accounts are turned off on this server") ?? false);

    expect(document.body.textContent).toContain("Accounts are turned off on this server, so device management is unavailable.");
    expect(document.body.textContent).not.toContain("Sign in from the");
    expect(mounted.container.querySelectorAll("button").length).toBe(0);
    expect(calls.filter((c) => c.url.startsWith("/fleet") || c.url.startsWith("/device"))).toHaveLength(0);
  });
});

describe("Device management view - device list and metrics", () => {
  it("shows heartbeat and current base URL for online devices and renders refreshable CPU, memory, disk, and uptime metrics when expanded", async () => {
    const calls = route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("web-01"));
    expect(card?.textContent).toContain("Online");
    expect(card?.textContent).toContain("Reported by");
    expect(card?.textContent).not.toContain("https://nexterm.example.com");
    await expandDetails(card);
    expect(card?.textContent).toContain("https://nexterm.example.com");

    expect([...(card?.querySelectorAll("button") ?? [])].some((b) => b.textContent?.trim() === "Metrics")).toBe(false);
    await flushUntil(() => card?.textContent?.includes("12.5%") ?? false);
    expect(card?.textContent).toContain("8.0 GiB / 16.0 GiB");
    expect(card?.textContent).toContain("100 GiB / 200 GiB");
    expect(card?.textContent).toContain("1d 2h");

    const refresh = card?.querySelector<HTMLButtonElement>('button[aria-label="Refresh metrics"]');
    expect(refresh).not.toBeNull();
    click(refresh as HTMLButtonElement);
    await flushUntil(() => calls.filter((c) => c.url === "/fleet/devices/d-1/metrics").length === 2);
  });

  it("uses the fallback freshness threshold for missing and invalid intervals", () => {
    expect(metricsGapThreshold(undefined)).toBe(180_000);
    expect(metricsGapThreshold(0)).toBe(180_000);
    expect(metricsGapThreshold(-1)).toBe(180_000);
    expect(metricsGapThreshold(Number.NaN)).toBe(180_000);
    expect(metricsGapThreshold(Number.POSITIVE_INFINITY)).toBe(180_000);
  });

  it("breaks a four-minute gap and expires latest when the interval is unknown", async () => {
    const start = NOW - 600_000;
    const samples = [
      metricAt(start, 1),
      metricAt(start + 60_000, 2),
      metricAt(start + 300_000, 3),
      metricAt(start + 360_000, 4),
    ];
    route(() => ({
      payload: {
        samples,
        latest: samples[samples.length - 1],
        windowStart: start,
        windowEnd: NOW,
        sampleCount: samples.length,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector("polyline") !== null);

    expect(container.querySelectorAll("polyline")).toHaveLength(6); // one trend line per metric chart, each broken into two segments
    expect(container.textContent).toContain("Data not updated for");
    expect(container.textContent).toContain("not updated");
  });

  it("ages latest with the local clock and keeps late responses from reverting freshness", async () => {
    vi.useFakeTimers();
    try {
      vi.setSystemTime(NOW);
      route(() => ({
        payload: {
          samples: [metricAt(NOW - 170_000, 11)],
          latest: metricAt(NOW - 170_000, 11),
          windowStart: NOW - 2 * 3600_000,
          windowEnd: NOW - 3600_000,
          sampleCount: 1,
          sampleIntervalMs: 60_000,
        },
      }));
      const container = mountMetrics();
      await flushUntil(() => container.textContent?.includes("11.0%") ?? false);
      expect(container.textContent).not.toContain("Data not updated for");

      await act(async () => {
        await vi.advanceTimersByTimeAsync(11_000);
      });
      expect(container.textContent).toContain("Data not updated for");

      const oldRequest = deferred<MockResponse>();
      mocks.fetch.mockImplementation(() => oldRequest.promise);
      click(container.querySelector('button[aria-label="Refresh metrics"]') as HTMLButtonElement);
      const nextRequest = deferred<MockResponse>();
      mocks.fetch.mockImplementation(() => nextRequest.promise);
      act(() => {
        mounted?.root.render(createElement(MetricsPanel, { deviceId: "d-2", online: true }));
      });
      nextRequest.resolve(jsonResponse({
        samples: [metricAt(NOW + 11_000 - 30_000, 22)],
        latest: metricAt(NOW + 11_000 - 30_000, 22),
        windowStart: NOW - 2 * 3600_000,
        windowEnd: NOW - 3600_000,
        sampleCount: 1,
        sampleIntervalMs: 60_000,
      }));
      await flushUntil(() => container.textContent?.includes("22.0%") ?? false);
      expect(container.textContent).not.toContain("Data not updated for");

      oldRequest.resolve(jsonResponse({
        samples: [metricAt(NOW - 600_000, 33)],
        latest: metricAt(NOW - 600_000, 33),
        windowStart: NOW - 2 * 3600_000,
        windowEnd: NOW - 3600_000,
        sampleCount: 1,
        sampleIntervalMs: 60_000,
      }));
      await flush();
      expect(container.textContent).toContain("22.0%");
      expect(container.textContent).not.toContain("33.0%");
      expect(container.textContent).not.toContain("Data not updated for");
    } finally {
      vi.useRealTimers();
    }
  });

  it("uses independent latest and reports the actual window, raw count, and stale state", async () => {
    const start = NOW - 24 * 3600_000;
    const latest = metricAt(NOW - 600_000, 99);
    route(() => ({
      payload: {
        samples: [metricAt(start, 1), metricAt(start + 60_000, 2)],
        latest,
        windowStart: start,
        windowEnd: NOW,
        sampleCount: 17280,
        downsampled: true,
        sampleIntervalMs: 60_000,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.textContent?.includes("99.0%") ?? false);

    expect(container.textContent).toContain("99.0%");
    expect(container.textContent).toContain("Data not updated for 10 min");
    expect(container.textContent).not.toContain("Trend window");
    expect(container.textContent).not.toContain("samples");
    expect(container.textContent).not.toContain("Stale threshold");
    expect(container.textContent).toContain(formatTime(latest.ts));
  });

  it("labels the y and x axes of every metric chart", async () => {
    const start = NOW - 24 * 3600_000;
    route(() => ({
      payload: {
        samples: [metricAt(NOW - 120_000, 1), metricAt(NOW - 60_000, 2)],
        latest: metricAt(NOW - 60_000, 2),
        windowStart: start,
        windowEnd: NOW,
        sampleIntervalMs: 60_000,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector("polyline") !== null);

    const charts = container.querySelectorAll('svg[role="slider"]');
    expect(charts).toHaveLength(3);
    const yLabels = (svg: Element) => [...svg.querySelectorAll('text[data-axis="y"]')].map((t) => t.textContent);
    expect(yLabels(charts[0])).toEqual(["0%", "50%", "100%"]);
    // Memory and disk show the GiB scale of the latest capacity.
    expect(yLabels(charts[1])).toEqual(["0", formatBytes(metricAt(NOW, 0).mem_total / 2), formatBytes(metricAt(NOW, 0).mem_total)]);
    expect(yLabels(charts[2])[2]).toBe(formatBytes(metricAt(NOW, 0).disk_total));
    for (const chart of charts) {
      const xLabels = [...chart.querySelectorAll('text[data-axis="x"]')].map((t) => t.textContent ?? "");
      expect(xLabels.length).toBeGreaterThanOrEqual(3);
      for (const label of xLabels) expect(label).toMatch(/^\d{2}:\d{2}$/);
    }
  });

  it("keeps the dated labels of two days apart and inside a narrow chart", async () => {
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 330, 120));
    // Midnight, which gets a label, is close to the right edge.
    const end = new Date(NOW).setHours(0, 30, 0, 0);
    const start = end - 48 * 3600_000;
    route(() => ({
      payload: { samples: [metricAt(start, 1), metricAt(end, 2)], latest: metricAt(end, 2), windowStart: start, windowEnd: end, sampleIntervalMs: 60_000 },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector('svg[role="slider"]') !== null);
    const svg = container.querySelector('svg[role="slider"]')!;
    expect(svg.getAttribute("width")).toBe("330");
    const labels = [...svg.querySelectorAll('text[data-axis="x"]')].map((label) => {
      const half = (label.textContent!.length * 0.6 * Number(label.getAttribute("font-size"))) / 2;
      return { left: Number(label.getAttribute("x")) - half, right: Number(label.getAttribute("x")) + half };
    });
    expect(labels.length).toBeGreaterThanOrEqual(1);
    expect(labels[0]!.left).toBeGreaterThanOrEqual(0);
    expect(labels.at(-1)!.right).toBeLessThanOrEqual(330);
    for (let i = 1; i < labels.length; i++) expect(labels[i]!.left).toBeGreaterThan(labels[i - 1]!.right);
  });

  it("switches the time range by requesting since_ms and shows the matching data", async () => {
    const urls: string[] = [];
    route((url) => {
      urls.push(url);
      const hourly = url.includes("since_ms=");
      const ts = NOW - 60_000;
      return {
        payload: {
          samples: [metricAt(ts, hourly ? 55 : 11)],
          latest: metricAt(ts, hourly ? 55 : 11),
          windowStart: hourly ? NOW - 3600_000 : NOW - 24 * 3600_000,
          windowEnd: NOW,
          sampleIntervalMs: 60_000,
        },
      };
    });
    const container = mountMetrics();
    await flushUntil(() => container.textContent?.includes("11.0%") ?? false);
    expect(urls[0]).toBe("/fleet/devices/d-1/metrics");
    const labels = [...container.querySelectorAll('[aria-label="Time range"] button')].map((b) => b.textContent);
    expect(labels).toEqual(["1 hour", "6 hours", "24 hours", "48 hours"]);
    expect(container.querySelector('[aria-label="Time range"] button[aria-pressed="true"]')?.textContent).toBe("24 hours");

    click(buttonByText(container, "1 hour") as HTMLButtonElement);
    await flushUntil(() => container.textContent?.includes("55.0%") ?? false);
    const since = Number(new URL(urls[urls.length - 1], "http://x").searchParams.get("since_ms"));
    expect(Math.abs(Date.now() - 3600_000 - since)).toBeLessThan(60_000);
    expect(container.querySelector('[aria-label="Time range"] button[aria-pressed="true"]')?.textContent).toBe("1 hour");
  });

  it("shows a hover readout with time and value", async () => {
    const t1 = NOW - 120_000;
    route(() => ({
      payload: {
        samples: [metricAt(t1 - 60_000, 10), metricAt(t1, 42.5)],
        latest: metricAt(t1, 42.5),
        windowStart: NOW - 3600_000,
        windowEnd: NOW,
        sampleIntervalMs: 60_000,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector("polyline") !== null);
    const svg = container.querySelector('svg[role="slider"]') as SVGSVGElement;
    const width = Number(svg.getAttribute("width"));
    const height = Number(svg.getAttribute("height"));
    svg.getBoundingClientRect = () => ({ left: 0, top: 0, width, height, right: width, bottom: height, x: 0, y: 0, toJSON: () => ({}) });
    expect(svg.querySelector('[data-testid="metric-tooltip"]')).toBeNull();
    const hit = svg.querySelector("rect") as SVGRectElement;
    // The chart is drawn 1:1 in pixels, so the right edge of the hit area is the newest point.
    const plotRight = Number(hit.getAttribute("x")) + Number(hit.getAttribute("width"));
    act(() => {
      hit.dispatchEvent(new MouseEvent("pointermove", { bubbles: true, clientX: plotRight - 1 }));
    });
    const tooltip = svg.querySelector('[data-testid="metric-tooltip"]');
    expect(tooltip?.textContent).toContain("CPU 42.5%");
    const box = tooltip?.querySelector("rect") as SVGRectElement;
    expect(Number(box.getAttribute("x"))).toBeGreaterThanOrEqual(Number(hit.getAttribute("x")));
    expect(Number(box.getAttribute("x")) + Number(box.getAttribute("width"))).toBeLessThanOrEqual(plotRight);
  });

  it("reads a value with a finger and with the arrow keys", async () => {
    const samples = [metricAt(NOW - 180_000, 10), metricAt(NOW - 120_000, 20), metricAt(NOW - 60_000, 30)];
    route(() => ({ payload: { samples, latest: samples[2], windowStart: samples[0]!.ts, windowEnd: samples[2]!.ts, sampleIntervalMs: 60_000 } }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector("polyline") !== null);
    const svg = container.querySelector('svg[role="slider"]') as SVGSVGElement;
    const width = Number(svg.getAttribute("width"));
    svg.getBoundingClientRect = () => new DOMRect(0, 0, width, 120);
    const readout = () => svg.querySelector('[data-testid="metric-tooltip"]')?.textContent ?? null;
    const touch = (type: string, target: Element, clientX = 0) => act(() => {
      const event = new MouseEvent(type, { bubbles: true, clientX });
      Object.defineProperty(event, "pointerType", { value: "touch" });
      target.dispatchEvent(event);
    });
    const hit = svg.querySelector("rect")!;
    touch("pointerdown", hit, Number(hit.getAttribute("x")) + 1);
    expect(readout()).toContain("CPU 10.0%");
    touch("pointerout", hit);
    expect(readout()).toContain("CPU 10.0%");
    touch("pointerdown", document.body);
    expect(readout()).toBeNull();

    const press = (key: string) => {
      act(() => { svg.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })); });
      return svg.getAttribute("aria-valuetext");
    };
    expect(press("ArrowLeft")).toContain("CPU 30.0%");
    expect(press("ArrowLeft")).toContain("CPU 20.0%");
    expect(press("Home")).toContain("CPU 10.0%");
    expect(press("ArrowLeft")).toContain("CPU 10.0%");
    expect(press("End")).toContain("CPU 30.0%");
    press("Escape");
    expect(readout()).toBeNull();
  });

  it("keeps the chosen sample when a refresh drops older ones", () => {
    const samples = [metricAt(NOW - 180_000, 10), metricAt(NOW - 120_000, 20), metricAt(NOW - 60_000, 30)];
    const chart = (from: number) => createElement(MetricTrendChart, { kind: "cpu", samples: samples.slice(from), latest: samples[2]! });
    const view = mount(chart(0));
    try {
      const svg = view.container.querySelector('svg[role="slider"]')!;
      for (const key of ["ArrowLeft", "ArrowLeft"]) act(() => { svg.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true })); });
      const now = () => [svg.getAttribute("aria-valuenow"), svg.getAttribute("aria-valuemax"), svg.getAttribute("aria-valuetext")];
      expect(now()).toEqual(["1", "2", expect.stringContaining("CPU 20.0%")]);
      act(() => view.root.render(chart(1)));
      expect(now()).toEqual(["0", "1", expect.stringContaining("CPU 20.0%")]);
      act(() => view.root.render(chart(2)));
      expect(now()).toEqual(["0", "0", expect.stringContaining("CPU 30.0%")]);
      expect(svg.querySelector('[data-testid="metric-tooltip"]')).toBeNull();
    } finally {
      view.unmount();
    }
  });

  it("draws the charts in pixels so text and height stay fixed as the card width changes", async () => {
    const observers: { callback: ResizeObserverCallback; targets: Element[] }[] = [];
    vi.stubGlobal("ResizeObserver", class {
      targets: Element[] = [];
      constructor(callback: ResizeObserverCallback) {
        observers.push({ callback, targets: this.targets });
      }
      observe(target: Element) { this.targets.push(target); }
      unobserve() {}
      disconnect() {}
    });
    route(() => ({
      payload: {
        samples: [metricAt(NOW - 120_000, 1), metricAt(NOW - 60_000, 2)],
        latest: metricAt(NOW - 60_000, 2),
        windowStart: NOW - 24 * 3600_000,
        windowEnd: NOW,
        sampleIntervalMs: 60_000,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector("polyline") !== null);
    const resize = (width: number) => act(() => {
      for (const o of observers) {
        o.callback(o.targets.map((target) => ({ target, contentRect: { width } }) as unknown as ResizeObserverEntry), {} as ResizeObserver);
      }
    });
    const measure = () => {
      const svg = container.querySelector('svg[role="slider"]') as SVGSVGElement;
      const axisText = svg.querySelector('text[data-axis="y"]') as SVGTextElement;
      return {
        viewBox: svg.getAttribute("viewBox"),
        width: svg.getAttribute("width"),
        height: svg.getAttribute("height"),
        fontSize: axisText.getAttribute("font-size"),
        xTicks: svg.querySelectorAll('text[data-axis="x"]').length,
      };
    };

    resize(260);
    const narrow = measure();
    resize(880);
    const wide = measure();
    expect(narrow.viewBox).toBe(`0 0 260 ${narrow.height}`);
    expect(wide.viewBox).toBe(`0 0 880 ${wide.height}`);
    // One viewBox unit is one CSS pixel at every width, so the text is drawn at its font size.
    expect(narrow.width).toBe("260");
    expect(wide.width).toBe("880");
    expect(wide.height).toBe(narrow.height);
    expect(Number(narrow.fontSize)).toBeGreaterThan(0);
    expect(wide.fontSize).toBe(narrow.fontSize);
    expect(narrow.xTicks).toBeGreaterThanOrEqual(2);
    expect(wide.xTicks).toBeGreaterThan(narrow.xTicks);
  });

  it("reports a valid empty window with an independent latest outside it as zero samples", async () => {
    const latest = metricAt(NOW + 60_000, 66);
    route(() => ({
      payload: {
        samples: [],
        latest,
        windowStart: NOW - 3600_000,
        windowEnd: NOW,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.textContent?.includes(formatTime(latest.ts)) ?? false);

    expect(container.textContent).toContain("66.0%");
    expect(container.textContent).toContain("No data in the selected time range.");
    expect(container.textContent).not.toContain("Sample count");
  });

  it("keeps independent latest visible when the trend fails", async () => {
    route(() => ({
      payload: {
        samples: [],
        latest: metricAt(NOW - 60_000, 66),
        windowStart: NOW - 3600_000,
        windowEnd: NOW,
        seriesError: "context deadline exceeded",
      },
    }));
    const container = mountMetrics("d-1", false);
    await flushUntil(() => container.textContent?.includes("Device offline") || container.textContent?.includes("Could not load trends") || false);

    expect(container.textContent).toContain("66.0%");
    expect(container.textContent).toContain("Could not load trends");
    expect(container.textContent).toContain("context deadline exceeded");
    expect(container.textContent).not.toContain("The device is offline and has no recent metrics.");
  });

  it("does not confuse a trend failure without latest with an empty device", async () => {
    route(() => ({
      payload: {
        samples: [],
        windowStart: NOW - 3600_000,
        windowEnd: NOW,
        seriesError: "database unavailable",
      },
    }));
    const container = mountMetrics("d-1", false);
    await flushUntil(() => container.textContent?.includes("Could not load trends") ?? false);

    expect(container.textContent).toContain("database unavailable");
    expect(container.textContent).not.toContain("The device is offline and has no recent metrics.");
  });

  it("uses the requested window for a single sample time axis", async () => {
    route(() => ({
      payload: {
        samples: [metricAt(NOW - 3600_000, 12.5)],
        latest: metricAt(NOW - 3600_000, 12.5),
        windowStart: NOW - 2 * 3600_000,
        windowEnd: NOW,
        sampleCount: 1,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector("circle") !== null);

    // The sample sits halfway through the requested two-hour window, so it is drawn at the middle of the plot.
    const hit = container.querySelector('svg[role="slider"] rect') as SVGRectElement;
    const middle = Number(hit.getAttribute("x")) + Number(hit.getAttribute("width")) / 2;
    expect(Number(container.querySelector("circle")?.getAttribute("cx"))).toBeCloseTo(middle, 5);
  });

  it("breaks the trend line across missing intervals", async () => {
    const start = NOW - 1000_000;
    const samples = [
      metricAt(start, 1),
      metricAt(start + 60_000, 2),
      metricAt(start + 660_000, 3),
      metricAt(start + 720_000, 4),
    ];
    route(() => ({
      payload: {
        samples,
        latest: samples[samples.length - 1],
        windowStart: start,
        windowEnd: samples[samples.length - 1].ts,
        sampleCount: samples.length,
        sampleIntervalMs: 60_000,
      },
    }));
    const container = mountMetrics();
    await flushUntil(() => container.querySelector("polyline") !== null);

    expect(container.querySelectorAll("polyline")).toHaveLength(6);
  });

  it("does not show a previous device sample while switching or resolving out of order", async () => {
    const currentResponse = (ts: number, cpu: number) => {
      const latest = metricAt(ts, cpu);
      return {
        samples: [latest],
        latest,
        windowStart: NOW - 3600_000,
        windowEnd: NOW,
        sampleCount: 1,
      };
    };
    route(() => ({ payload: currentResponse(NOW - 60_000, 11) }));
    const container = mountMetrics();
    await flushUntil(() => container.textContent?.includes("11.0%") ?? false);

    const oldRequest = deferred<MockResponse>();
    mocks.fetch.mockImplementation(() => oldRequest.promise);
    click(container.querySelector('button[aria-label="Refresh metrics"]') as HTMLButtonElement);
    const nextRequest = deferred<MockResponse>();
    mocks.fetch.mockImplementation(() => nextRequest.promise);
    act(() => {
      mounted?.root.render(createElement(MetricsPanel, { deviceId: "d-2", online: true }));
    });

    expect(container.textContent).not.toContain("11.0%");
    nextRequest.resolve(jsonResponse(currentResponse(NOW - 30_000, 22)));
    await flushUntil(() => container.textContent?.includes("22.0%") ?? false);
    oldRequest.resolve(jsonResponse(currentResponse(NOW - 10_000, 33)));
    await flush();
    expect(container.textContent).toContain("22.0%");
    expect(container.textContent).not.toContain("33.0%");
  });

  it("does not infer latest samples or window metadata from a samples-only response", async () => {
    route(() => ({ payload: { samples: [metricAt(NOW - 60_000, 12.5)] } }));
    const container = mountMetrics();
    await flushUntil(() => container.textContent?.includes("The device has not reported metrics yet") ?? false);

    expect(container.textContent).not.toContain("12.5%");
    expect(container.textContent).not.toContain("Trend window");
    expect(container.textContent).not.toContain("Window completeness unknown");
  });

  it("keeps the offline empty state distinct from a trend error", async () => {
    route(() => ({ payload: { samples: [], windowStart: NOW - 3600_000, windowEnd: NOW } }));
    const container = mountMetrics("d-1", false);
    await flushUntil(() => container.textContent?.includes("The device is offline and has no recent metrics.") ?? false);

    expect(container.textContent).not.toContain("Could not load trends");
  });

  it("filters the current list locally by search and all/online/offline/revoked status without new requests", async () => {
    const calls = route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const cardOf = (name: string) => [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes(name));
    const requestCount = calls.length;
    const search = document.querySelector<HTMLInputElement>('input[aria-label="Search devices"]');
    const filter = document.querySelector<HTMLButtonElement>('button[aria-label="Device status filter"]');
    expect(search).not.toBeNull();
    expect(filter).not.toBeNull();

    setInputValue(search as HTMLInputElement, "DB-02");
    expect(cardOf("db-02")).toBeTruthy();
    expect(cardOf("web-01")).toBeFalsy();
    expect(cardOf("browser-01")).toBeFalsy();
    expect(cardOf("old-laptop")).toBeFalsy();

    setInputValue(search as HTMLInputElement, "");
    chooseSelectOption(document.body, "Device status filter", "Online");
    expect(cardOf("web-01")).toBeTruthy();
    expect(cardOf("db-02")).toBeFalsy();
    expect(cardOf("browser-01")).toBeFalsy();
    expect(cardOf("old-laptop")).toBeFalsy();

    chooseSelectOption(document.body, "Device status filter", "Offline");
    expect(cardOf("db-02")).toBeTruthy();
    expect(cardOf("browser-01")).toBeTruthy();
    expect(cardOf("web-01")).toBeFalsy();
    expect(cardOf("old-laptop")).toBeFalsy();

    chooseSelectOption(document.body, "Device status filter", "Enrollment revoked");
    expect(cardOf("old-laptop")).toBeTruthy();
    expect(cardOf("web-01")).toBeFalsy();
    expect(cardOf("db-02")).toBeFalsy();
    expect(cardOf("browser-01")).toBeFalsy();

    chooseSelectOption(document.body, "Device status filter", "All");
    expect(cardOf("web-01")).toBeTruthy();
    expect(cardOf("db-02")).toBeTruthy();
    expect(cardOf("browser-01")).toBeTruthy();
    expect(cardOf("old-laptop")).toBeFalsy();
    expect(document.body.textContent).toContain("1 device with revoked enrollment is hidden");
    expect(calls).toHaveLength(requestCount);
  });

  it("windows large lists without narrowing local search or removing owner and card actions", async () => {
    const devices = Array.from({ length: 60 }, (_, index) => ({
      ...AGENT_DEVICE,
      id: `d-${index}`,
      name: index === 59 ? "needle-device" : `device-${index}`,
      owner: { id: `owner-${index}`, username: `owner-${index}` },
      agent: {
        ...AGENT_DEVICE.agent,
        service_state: { ...AGENT_DEVICE.agent.service_state },
      },
    }));
    route(fleetHandler({ devices: { devices } }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("device-0") ?? false);
    const cardOf = (name: string) => [...document.querySelectorAll("section.nx-card")].find((card) => card.textContent?.includes(name));
    expect(document.querySelectorAll("section.nx-card").length).toBeLessThan(devices.length);

    const search = document.querySelector<HTMLInputElement>('input[aria-label="Search devices"]');
    if (!search) throw new Error("Device search input not found");
    act(() => search.focus());
    setInputValue(search, "needle-device");
    await flushUntil(() => cardOf("needle-device") !== undefined);

    const target = cardOf("needle-device");
    expect(target?.textContent).toContain("owner-59");
    expect([...(target?.querySelectorAll("button") ?? [])].map((button) => button.textContent?.trim())).toEqual(
      expect.arrayContaining(["Open workspace", "Details"]),
    );
    expect(target?.querySelector('button[aria-label="More actions"]')).not.toBeNull();
    expect(document.activeElement).toBe(search);

    setInputValue(search, "");
    expect(document.activeElement).toBe(search);
    expect(document.querySelectorAll("section.nx-card").length).toBeLessThan(devices.length);
  });

  it.each([40, 41])("keeps direct cards at 40 and windows at 41: %s devices", async (deviceCount) => {
    const devices = Array.from({ length: deviceCount }, (_, index) => ({
      ...AGENT_DEVICE,
      id: `boundary-${index}`,
      name: `boundary-${index}`,
      agent: {
        ...AGENT_DEVICE.agent,
        service_state: { ...AGENT_DEVICE.agent.service_state },
      },
    }));
    route(fleetHandler({ devices: { devices } }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("boundary-0") ?? false);

    const scroller = document.querySelector(".nx-pane > div.overflow-auto");
    const firstCard = [...document.querySelectorAll("section.nx-card")].find((card) => card.textContent?.includes("boundary-0"));
    expect(firstCard).not.toBeUndefined();
    if (deviceCount === 40) {
      expect(firstCard?.parentElement).toBe(scroller);
      expect(scroller?.querySelector("[data-index]")).toBeNull();
    } else {
      expect(firstCard?.parentElement).not.toBe(scroller);
      expect(scroller?.querySelector("[data-index]")).not.toBeNull();
      expect(document.querySelectorAll("section.nx-card").length).toBeLessThan(deviceCount);
    }
  });

  it("measures the virtualized list offset when the async list arrives and re-measures on layout change", async () => {
    const devices = Array.from({ length: 41 }, (_, index) => ({
      ...AGENT_DEVICE,
      id: `offset-${index}`,
      name: `offset-${index}`,
      agent: {
        ...AGENT_DEVICE.agent,
        service_state: { ...AGENT_DEVICE.agent.service_state },
      },
    }));
    route(fleetHandler({ devices: { devices } }));
    seedUser(SUPERADMIN);

    // Deterministic geometry: scroller top 100, list top 140 → 40px scroll margin. The list
    // element only mounts once the asynchronous device response arrives, so a mount-only
    // effect never sees it and the margin stays 0.
    let listTop = 140;
    const rectSpy = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      const top = this.classList.contains("overflow-auto")
        ? 100
        : this.classList.contains("shrink-0")
          ? listTop
          : 0;
      return {
        top,
        bottom: top + 100,
        left: 0,
        right: 100,
        width: 100,
        height: 100,
        x: 0,
        y: top,
        toJSON: () => ({}),
      } as DOMRect;
    });
    try {
      mounted = mountWithClient(createElement(DevicesView));
      await flushUntil(() => document.body.textContent?.includes("offset-0") ?? false);

      const firstItem = document.querySelector<HTMLElement>('[data-index="0"]');
      expect(firstItem).not.toBeNull();
      expect(firstItem?.style.transform).toBe("translateY(-40px)");

      // Layout change: the list moves down and a resize re-measures the margin.
      act(() => {
        listTop = 180;
        window.dispatchEvent(new Event("resize"));
      });
      await flush();
      expect(firstItem?.style.transform).toBe("translateY(-80px)");
    } finally {
      rectSpy.mockRestore();
    }
  });

  it("re-measures the virtual offset when the enrollment panel opens and closes without a resize", async () => {
    const devices = Array.from({ length: 41 }, (_, index) => ({
      ...AGENT_DEVICE,
      id: `enroll-${index}`,
      name: `enroll-${index}`,
      agent: {
        ...AGENT_DEVICE.agent,
        service_state: { ...AGENT_DEVICE.agent.service_state },
      },
    }));
    route(fleetHandler({ devices: { devices } }));
    seedUser(SUPERADMIN);

    // Deterministic geometry: scroller top 100; the list sits at top 140, or 260 once the
    // enrollment panel renders above it. No window resize is ever dispatched — the panel
    // toggle alone must re-measure the offset.
    let enrollPanelShown = false;
    const rectSpy = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      const top = this.classList.contains("overflow-auto")
        ? 100
        : this.classList.contains("shrink-0")
          ? enrollPanelShown
            ? 260
            : 140
          : 0;
      return {
        top,
        bottom: top + 100,
        left: 0,
        right: 100,
        width: 100,
        height: 100,
        x: 0,
        y: top,
        toJSON: () => ({}),
      } as DOMRect;
    });
    try {
      mounted = mountWithClient(createElement(DevicesView));
      await flushUntil(() => document.body.textContent?.includes("enroll-0") ?? false);

      const firstItem = document.querySelector<HTMLElement>('[data-index="0"]');
      expect(firstItem).not.toBeNull();
      expect(firstItem?.style.transform).toBe("translateY(-40px)");

      const enrollButton = [...document.querySelectorAll("button")].find(
        (button) =>
          button.getAttribute("aria-expanded") !== null &&
          button.textContent?.includes("Enroll a new device"),
      );
      if (!enrollButton) throw new Error("Enrollment toggle not found");

      enrollPanelShown = true;
      click(enrollButton);
      expect(document.getElementById("enroll-panel-title")?.textContent).toBe("Enroll a new device");
      expect(firstItem?.style.transform).toBe("translateY(-160px)");

      enrollPanelShown = false;
      click(enrollButton);
      await flush();
      expect(document.getElementById("enroll-panel-title")).toBeNull();
      expect(firstItem?.style.transform).toBe("translateY(-40px)");
    } finally {
      rectSpy.mockRestore();
    }
  });

  it("re-measures the virtual offset when the issued panel's native details toggles without a render or resize", async () => {
    const devices = Array.from({ length: 41 }, (_, index) => ({
      ...AGENT_DEVICE,
      id: `details-${index}`,
      name: `details-${index}`,
      agent: {
        ...AGENT_DEVICE.agent,
        service_state: { ...AGENT_DEVICE.agent.service_state },
      },
    }));
    route(fleetHandler({ devices: { devices } }));
    seedUser(SUPERADMIN);

    // Deterministic geometry: scroller top 100; the list sits at 140, +120 once the
    // enrollment panel opens, +80 once the issued-code view replaces the form, and +160
    // once the native advanced details expands. No window resize is ever dispatched.
    let enrollPanelShown = false;
    let issuedShown = false;
    let detailsOpen = false;
    const rectSpy = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      const top = this.classList.contains("overflow-auto")
        ? 100
        : this.classList.contains("shrink-0")
          ? 140 + (enrollPanelShown ? 120 : 0) + (issuedShown ? 80 : 0) + (detailsOpen ? 160 : 0)
          : 0;
      return {
        top,
        bottom: top + 100,
        left: 0,
        right: 100,
        width: 100,
        height: 100,
        x: 0,
        y: top,
        toJSON: () => ({}),
      } as DOMRect;
    });
    try {
      mounted = mountWithClient(createElement(DevicesView));
      await flushUntil(() => document.body.textContent?.includes("details-0") ?? false);

      const firstItem = document.querySelector<HTMLElement>('[data-index="0"]');
      expect(firstItem).not.toBeNull();
      expect(firstItem?.style.transform).toBe("translateY(-40px)");

      const enrollButton = [...document.querySelectorAll("button")].find(
        (button) =>
          button.getAttribute("aria-expanded") !== null &&
          button.textContent?.includes("Enroll a new device"),
      );
      if (!enrollButton) throw new Error("Enrollment toggle not found");
      enrollPanelShown = true;
      click(enrollButton);
      expect(firstItem?.style.transform).toBe("translateY(-160px)");

      // The code is issued automatically when the panel opens.
      issuedShown = true;
      await flushUntil(() => document.body.textContent?.includes("Waiting for the device to enroll") ?? false);
      expect(firstItem?.style.transform).toBe("translateY(-240px)");

      const details = [...document.querySelectorAll("details")].find((d) => d.querySelector("summary")?.textContent === "More options");
      const summary = details?.querySelector("summary");
      if (!details || !summary) throw new Error("Advanced details not found");

      // Expanding the native details fires no React render and no resize; only the
      // toggle-driven measurement can pick up the new offset.
      detailsOpen = true;
      click(summary);
      await flushUntil(() => firstItem?.style.transform !== "translateY(-240px)");
      expect(details.open).toBe(true);
      expect(firstItem?.style.transform).toBe("translateY(-400px)");

      detailsOpen = false;
      click(summary);
      await flushUntil(() => firstItem?.style.transform !== "translateY(-400px)");
      expect(details.open).toBe(false);
      expect(firstItem?.style.transform).toBe("translateY(-240px)");
    } finally {
      rectSpy.mockRestore();
    }
  });

  it("shows offline badges and offline autostart hints for offline devices", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("db-02") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("db-02"));
    expect(card?.textContent).toContain("Offline");
    expect(buttonByText(card, "Open workspace")).toBeUndefined();
    expect(buttonByText(card, "Offline reason")).toBeDefined();
    await expandDetails(card);
    expect(card?.textContent).toContain("Device offline: settings saved; they take effect once the device is online");
    expect(card?.textContent).toContain("Not running");
  });

  it("reports missing runtime status for non-agent devices and provides no actions for revoked devices", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("browser-01") ?? false);

    const browserCard = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("browser-01"));
    expect(browserCard?.textContent).toContain("so there is no status or metrics");
    expect([...(browserCard?.querySelectorAll("button") ?? [])].some((b) => b.textContent?.trim() === "Metrics")).toBe(false);

    expect([...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("old-laptop"))).toBeUndefined();
    chooseSelectOption(document.body, "Device status filter", "Enrollment revoked");
    const revokedCard = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("old-laptop"));
    expect(revokedCard?.textContent).toContain("Enrollment revoked");
    expect(revokedCard?.querySelectorAll("button")).toHaveLength(0);
  });

  it("shows enrollment guidance for an empty list and an error with retry for a failed list request", async () => {
    route(fleetHandler({ devices: { devices: [] } }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("No enrolled devices yet.") ?? false);
    mounted.unmount();

    route(() => ({ status: 500, payload: { error: { code: "internal", message: "database error" } } }));
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("Failed to load device list") ?? false);
    expect(document.body.textContent).toContain("database error");
  });
});

describe("Device management view - enrollment code issuance", () => {
  const openPanel = async () => {
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device")) as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("Waiting for the device to enroll") ?? false);
  };
  const buttonTexts = () => [...document.querySelectorAll("button")].map((b) => b.textContent?.trim());

  it("issues a code on open and, without a release version from /healthz, falls back to the manual commands with the usage guidance", async () => {
    const calls = route(fleetHandler());
    seedUser(SUPERADMIN);
    await openPanel();

    const enrollCalls = calls.filter((c) => c.url === "/device/enroll-codes");
    expect(enrollCalls).toHaveLength(1);
    expect(enrollCalls[0].method).toBe("POST");
    expect(enrollCalls[0].body).toEqual({ ttl_ms: 900_000 });

    const text = document.body.textContent ?? "";
    expect(text).toContain("An enrollment code can be used only once, and the device credential is stored only on the device.");
    expect(text).toContain("Enrollment code expires in 15 minutes");
    expect(text).toContain("Cannot read the server version");
    expect(text).toContain("starts automatically at user sign-in");
    expect(text).not.toContain("Advanced notes");
    expect(text).not.toContain("hash");
    const labels = buttonTexts();
    expect(labels).toContain("Close");
    expect(labels).not.toContain("Done");
    expect(labels).not.toContain("Refresh device list");

    // The data directory is optional: the CLI resolves --data-dir > NEXTERM_DATA_DIR > default itself.
    const codes = [...document.querySelectorAll("code")].map((c) => c.textContent ?? "");
    expect(codes).toContain(
      `nexterm-agent enroll --server 'https://nexterm.example.com' --code 'fleet-code-1'`,
    );
    expect(codes).toContain(`nexterm-agent install`);
    // The fallback address lives inside the "More options" disclosure.
    const more = [...document.querySelectorAll("details")].find((d) => d.querySelector("summary")?.textContent === "More options");
    expect(more?.open).toBe(false);
    expect(more?.textContent).toContain(
      `nexterm-agent enroll --server 'http://10.0.0.8:8080' --code 'fleet-code-1' --insecure`,
    );
  });

  it("keeps the issued code valid when the panel is closed and reopened, and issues a new one after a view remount", async () => {
    const calls = route(fleetHandler());
    seedUser(SUPERADMIN);
    await openPanel();
    const enrollToggle = () =>
      [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device") && b.getAttribute("aria-expanded") !== null) as HTMLButtonElement;
    const issueCount = () => calls.filter((c) => c.url === "/device/enroll-codes").length;
    expect(issueCount()).toBe(1);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Close") as HTMLButtonElement);
    expect(document.getElementById("enroll-panel-title")).toBeNull();
    expect(enrollToggle().getAttribute("aria-expanded")).toBe("false");

    click(enrollToggle());
    expect(document.body.textContent).toContain("Waiting for the device to enroll");
    expect(issueCount()).toBe(1);
    await flush();

    mounted?.unmount();
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    click(enrollToggle());
    await flushUntil(() => issueCount() === 2);
  });

  it("closes the panel on Escape", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    await openPanel();
    act(() => {
      document.getElementById("enroll-panel-title")?.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(document.getElementById("enroll-panel-title")).toBeNull();
  });

  it("reports a plain-language error with a retry button when the code cannot be generated", async () => {
    let fail = true;
    const handler = fleetHandler();
    route((url, method, body) =>
      url === "/device/enroll-codes" && fail
        ? { status: 500, payload: { error: { code: "internal", message: "database error" } } }
        : handler(url, method, body),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device")) as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("Failed to generate the enrollment code") ?? false);
    expect(document.body.textContent).toContain("Check your network and try again.");
    fail = false;
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Retry" && b.closest("#enroll-panel-title, section[aria-labelledby]")) as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("Waiting for the device to enroll") ?? false);
  });

  it("explains how to proceed when no base URL is configured and issues no code", async () => {
    const calls = route(fleetHandler({ baseUrls: { base_urls: [] } }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device")) as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("No enrollment address is configured") ?? false);
    expect(buttonTexts()).toContain("Configure enrollment address");
    expect(calls.some((c) => c.url === "/device/enroll-codes")).toBe(false);
  });

  it("reports a clear error when copying a manual command while the clipboard is unavailable", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    await openPanel();

    vi.stubGlobal("navigator", { clipboard: undefined });
    click(document.querySelector<HTMLButtonElement>('button[aria-label="Copy enrollment code"]') as HTMLButtonElement);
    await flush();
    expect(document.body.textContent).toContain("Copy failed");
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("manually");
  });

  it("gates issuance and overwrite saving on base URL loading, error, and ready states and allows retry after failure", async () => {
    const firstBaseUrls = deferred<{ ok: boolean; status: number; text: () => Promise<string> }>();
    let baseUrlCalls = 0;
    let enrollCalls = 0;
    mocks.fetch.mockImplementation(async (url: string, init: RequestInit) => {
      const u = String(url);
      const method = init.method ?? "GET";
      if (u === "/fleet/devices" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ devices: [AGENT_DEVICE] }) };
      }
      if (u === "/fleet/base-urls" && method === "GET") {
        baseUrlCalls += 1;
        if (baseUrlCalls === 1) return firstBaseUrls.promise;
        return { ok: true, status: 200, text: async () => JSON.stringify({ base_urls: BASE_URLS }) };
      }
      if (u === "/healthz" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true, version: "0.2.2" }) };
      }
      if (u === "/device/enroll-codes" && method === "POST") {
        enrollCalls += 1;
        return { ok: true, status: 200, text: async () => JSON.stringify({ code: "ready-code", expires_at: NOW + 900_000 }) };
      }
      return { ok: false, status: 404, text: async () => JSON.stringify({ error: { code: "not_found", message: u } }) };
    });
    vi.stubGlobal("fetch", mocks.fetch);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device")) as HTMLButtonElement);
    expect(enrollCalls).toBe(0);
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Expand to edit") as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("Reading enrollment address") ?? false);
    expect(document.querySelector('input[aria-label="New enrollment address"]')).toBeNull();
    expect([...document.querySelectorAll("button")].some((b) => b.textContent?.includes("Save changes"))).toBe(false);

    await act(async () => {
      firstBaseUrls.reject(new Error("address service unavailable"));
      await firstBaseUrls.promise.catch(() => {});
    });
    await flushUntil(() => document.body.textContent?.includes("Cannot read the enrollment address") ?? false);
    expect(document.body.textContent).toContain("address service unavailable");
    expect(enrollCalls).toBe(0);
    expect(document.querySelector('input[aria-label="New enrollment address"]')).toBeNull();

    const baseCard = document.querySelector("#fleet-base-urls");
    const retry = [...(baseCard?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === "Retry");
    expect(retry).toBeTruthy();
    click(retry as HTMLButtonElement);
    await flushUntil(() => baseUrlCalls === 2 && document.querySelector('input[aria-label="New enrollment address"]') !== null);
    const save = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Save changes"));
    expect(save).toBeTruthy();

    // The code is issued automatically once the base URLs are ready.
    await flushUntil(() => enrollCalls === 1);
  });
});

describe("Device management view - revocation and autostart", () => {
  it("requires confirmation to revoke and sends POST before refreshing the list", async () => {
    const calls = route(fleetHandler());
    mocks.ask.mockResolvedValue(true);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("web-01"));
    pickMenuItem(card, "Revoke enrollment");
    await flushUntil(() => calls.some((c) => c.url === "/fleet/devices/d-1/revoke"));

    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("cannot be undone");
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("generate a new enrollment code");
    expect(calls.filter((c) => c.url === "/fleet/devices" && c.method === "GET").length).toBeGreaterThanOrEqual(2);
  });

  it("sends no request when revoke confirmation is canceled", async () => {
    const calls = route(fleetHandler());
    mocks.ask.mockResolvedValue(false);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("web-01"));
    pickMenuItem(card, "Revoke enrollment");
    await flushUntil(() => mocks.ask.mock.calls.length === 1);

    expect(calls.some((c) => c.url.includes("/revoke"))).toBe(false);
  });

  it("applies autostart changes to online devices directly without confirmation", async () => {
    const calls = route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("web-01"));
    await expandDetails(card);
    const checkbox = card?.querySelector<HTMLInputElement>('input[aria-label="Start automatically at sign-in"]');
    expect(checkbox?.checked).toBe(true);
    click(checkbox as HTMLInputElement);
    await flushUntil(() => calls.some((c) => c.url === "/fleet/devices/d-1/autostart"));

    expect(mocks.ask).not.toHaveBeenCalled();
    const autostartCall = calls.find((c) => c.url === "/fleet/devices/d-1/autostart");
    expect(autostartCall?.body).toEqual({ desired: false });
  });

  it("offers no autostart for a desktop exposing its local terminals", async () => {
    const desk = {
      ...AGENT_DEVICE, id: "d-desk", name: "desk-01", kind: "local-helper",
      agent: { ...AGENT_DEVICE.agent, desired_autostart: false, service_state: { installed: false, enabled: false, active: false, last_reconcile_at: NOW - 60_000 } },
    };
    route(fleetHandler({ devices: { devices: [desk] } }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("desk-01") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("desk-01"));
    await expandDetails(card);
    expect(card?.textContent).toContain("Device agent service");
    expect(card?.querySelector('input[aria-label="Start automatically at sign-in"]')).toBeNull();
  });

  it("marks an agent device and a local-helper device that share one helper, and no others", async () => {
    const withDigest = (device: typeof AGENT_DEVICE, id: string, name: string, kind: string, digest?: string, instance?: string) => ({
      ...device, id, name, kind, agent: { ...device.agent, state_digest: digest, helper_instance_id: instance },
    });
    const devices = [
      withDigest(AGENT_DEVICE, "d-a", "box-agent", "agent", "same", "inst-1"),
      withDigest(AGENT_DEVICE, "d-l", "box-desktop", "local-helper", "same", "inst-1"),
      withDigest(AGENT_DEVICE, "d-o", "other-box", "agent", "different", "inst-3"),
      withDigest(AGENT_DEVICE, "d-n", "no-digest", "agent"),
      withDigest(AGENT_DEVICE, "d-t", "twin-box", "agent", "same", "inst-2"),
      withDigest(AGENT_DEVICE, "d-old", "old-agent", "agent", "same"),
    ];
    route(fleetHandler({ devices: { devices } }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("box-agent") ?? false);

    const cardOf = (name: string) => [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes(name));
    expect(cardOf("box-agent")?.textContent).toContain("Shares the persistent terminal with the local terminal");
    expect(cardOf("box-desktop")?.textContent).toContain("Shares the persistent terminal with \"box-agent\"");
    expect(cardOf("other-box")?.textContent).not.toContain("Shares the persistent terminal");
    expect(cardOf("no-digest")?.textContent).not.toContain("Shares the persistent terminal");
    // Same digest but another instance id (another machine), or no id (older agent): never paired.
    expect(cardOf("twin-box")?.textContent).not.toContain("Shares the persistent terminal");
    expect(cardOf("old-agent")?.textContent).not.toContain("Shares the persistent terminal");
  });

  it("confirms that offline autostart changes only save desired state", async () => {
    const calls = route(fleetHandler());
    mocks.ask.mockResolvedValue(true);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("db-02") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("db-02"));
    await expandDetails(card);
    const checkbox = card?.querySelector<HTMLInputElement>('input[aria-label="Start automatically at sign-in"]');
    expect(checkbox?.checked).toBe(false);
    click(checkbox as HTMLInputElement);
    await flushUntil(() => calls.some((c) => c.url === "/fleet/devices/d-2/autostart"));

    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("is currently offline");
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("The settings are saved");
    const autostartCall = calls.find((c) => c.url === "/fleet/devices/d-2/autostart");
    expect(autostartCall?.body).toEqual({ desired: true });
  });
});

describe("Device management view - remote terminal switch and version note", () => {
  function cardWith(name: string) {
    return [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes(name));
  }

  it("states the remote terminal state on the card in plain Chinese", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    expect(cardWith("web-01")?.textContent).toContain("remote terminal on");
    expect(cardWith("db-02")?.textContent).toContain("remote terminal off");
  });

  it("turns the remote terminal on with one click, even for an offline device after its info dialog", async () => {
    const calls = route(fleetHandler());
    mocks.ask.mockResolvedValue(true);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("db-02") ?? false);

    const card = cardWith("db-02");
    await expandDetails(card);
    const checkbox = card?.querySelector<HTMLInputElement>('input[aria-label="Remote terminal"]');
    expect(checkbox?.checked).toBe(false);
    click(checkbox as HTMLInputElement);
    await flushUntil(() => calls.some((c) => c.url === "/fleet/devices/d-2/terminal-access"));

    expect(calls.find((c) => c.url === "/fleet/devices/d-2/terminal-access")?.body).toEqual({ enabled: true });
    await flushUntil(() => cardWith("db-02")?.textContent?.includes("remote terminal on") ?? false);
  });

  it("enables an online device without any confirmation", async () => {
    const calls = route(
      fleetHandler({ devices: { devices: [{ ...AGENT_DEVICE, agent: { ...AGENT_DEVICE.agent, terminal_enabled: false } }] } }),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const card = cardWith("web-01");
    await expandDetails(card);
    click(card?.querySelector<HTMLInputElement>('input[aria-label="Remote terminal"]') as HTMLInputElement);
    await flushUntil(() => calls.some((c) => c.url === "/fleet/devices/d-1/terminal-access"));

    expect(mocks.ask).not.toHaveBeenCalled();
  });

  it("asks before turning it off, explains existing connections stay open, and sends nothing when cancelled", async () => {
    const calls = route(fleetHandler());
    mocks.ask.mockResolvedValue(false);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const card = cardWith("web-01");
    await expandDetails(card);
    const checkbox = card?.querySelector<HTMLInputElement>('input[aria-label="Remote terminal"]') as HTMLInputElement;
    click(checkbox);
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    const message = String(mocks.ask.mock.calls[0]?.[0]);
    expect(message).toContain("rejects new remote terminal");
    expect(message).toContain("Existing connections are kept");
    await flush();
    expect(calls.some((c) => c.url.endsWith("/terminal-access"))).toBe(false);

    mocks.ask.mockResolvedValue(true);
    click(checkbox);
    await flushUntil(() => calls.some((c) => c.url === "/fleet/devices/d-1/terminal-access"));
    expect(calls.find((c) => c.url === "/fleet/devices/d-1/terminal-access")?.body).toEqual({ enabled: false });
    await flushUntil(() => cardWith("web-01")?.textContent?.includes("remote terminal off") ?? false);
  });

  it("labels an automatic upgrade failure apart from a background service error", async () => {
    const upgrade = "Automatic upgrade to 0.3.0 failed (The new version did not connect to the server within 120 seconds of starting); rolled back to the previous version at 2026-11-20 10:00:00";
    // Agents released before English became the source language write the upgrade failure in Chinese.
    const legacyUpgrade = "自动升级到 0.3.0 失败（新版本启动后 120 秒内未连上服务端），已于 2026-11-20 10:00:00 回滚到原版本";
    route(
      fleetHandler({
        devices: {
          server_version: "0.3.0",
          devices: [
            { ...AGENT_DEVICE, id: "d-up", name: "up-01", agent: { ...AGENT_DEVICE.agent, service_state: { installed: true, enabled: true, active: true, last_error: upgrade } } },
            { ...AGENT_DEVICE, id: "d-both", name: "both-01", agent: { ...AGENT_DEVICE.agent, service_state: { installed: true, enabled: true, active: true, last_error: "unit failed; " + upgrade } } },
            { ...AGENT_DEVICE, id: "d-old", name: "old-01", agent: { ...AGENT_DEVICE.agent, service_state: { installed: true, enabled: true, active: true, last_error: "unit stopped; " + legacyUpgrade } } },
          ],
        },
      }),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("both-01") ?? false);

    expect(cardWith("up-01")?.textContent).toContain(upgrade);
    expect(cardWith("up-01")?.textContent).not.toContain("Automatic upgrade failed:");
    expect(cardWith("up-01")?.textContent).not.toContain("Device agent service error");
    expect(cardWith("both-01")?.textContent).toContain("Device agent service error: unit failed");
    expect(cardWith("both-01")?.textContent).not.toContain("Device agent service error: unit failed; ");
    expect(cardWith("both-01")?.textContent).toContain(upgrade);
    expect(cardWith("old-01")?.textContent).toContain("Device agent service error: unit stopped");
    expect(cardWith("old-01")?.textContent).not.toContain("Device agent service error: unit stopped; ");
    expect(cardWith("old-01")?.textContent).toContain(legacyUpgrade);
  });

  it("explains missing Full Disk Access only for a Mac that reported it", async () => {
    const path = "/Users/ops/.local/bin/nexterm-agent";
    const reported = { installed: true, enabled: true, active: true, executable: path };
    route(
      fleetHandler({
        devices: {
          server_version: "0.3.0",
          devices: [
            { ...AGENT_DEVICE, id: "d-no", name: "denied-01", agent: { ...AGENT_DEVICE.agent, service_state: { ...reported, full_disk_access: "denied" } } },
            { ...AGENT_DEVICE, id: "d-yes", name: "granted-01", agent: { ...AGENT_DEVICE.agent, service_state: { ...reported, full_disk_access: "granted" } } },
            { ...AGENT_DEVICE, id: "d-none", name: "linux-01" },
          ],
        },
      }),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("denied-01") ?? false);

    for (const name of ["granted-01", "linux-01"]) expect(cardWith(name)?.textContent).not.toContain("Full Disk Access");
    const card = cardWith("denied-01");
    expect(card?.textContent).toContain("has not given nexterm-agent Full Disk Access");
    expect(card?.textContent).not.toContain(path);
    click([...(card?.querySelectorAll("button") ?? [])].find((button) => button.textContent === "How to fix") as HTMLButtonElement);
    await flushUntil(() => cardWith("denied-01")?.textContent?.includes(path) ?? false);
    expect(cardWith("denied-01")?.textContent).toContain("System Settings");
  });

  it("hints an outdated agent only when it is older than the server, both are release versions and the device is online", async () => {
    route(
      fleetHandler({
        devices: {
          server_version: "0.3.0",
          devices: [
            { ...AGENT_DEVICE, id: "d-old", name: "old-01", agent: { ...AGENT_DEVICE.agent, app_version: "0.2.2" } },
            { ...AGENT_DEVICE, id: "d-new", name: "new-01", agent: { ...AGENT_DEVICE.agent, app_version: "0.10.0" } },
            { ...AGENT_DEVICE, id: "d-same", name: "same-01", agent: { ...AGENT_DEVICE.agent, app_version: "v0.3.0" } },
            { ...AGENT_DEVICE, id: "d-dev", name: "dev-01", agent: { ...AGENT_DEVICE.agent, app_version: "dev" } },
            { ...AGENT_DEVICE, id: "d-zero", name: "zero-01", agent: { ...AGENT_DEVICE.agent, app_version: "0.0.0" } },
            OFFLINE_DEVICE,
          ],
        },
      }),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("old-01") ?? false);

    expect(cardWith("old-01")?.textContent).toContain("The device agent is too old (device 0.2.2, server 0.3.0)");
    expect(cardWith("old-01")?.textContent).toContain("nexterm-agent update");
    for (const name of ["new-01", "same-01", "dev-01", "zero-01", "db-02"]) {
      expect(cardWith(name)?.textContent).not.toContain("server 0.3.0");
    }
  });

  it("shows no version note when the server does not report its version", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    expect(cardWith("web-01")?.textContent).not.toContain("Server");
  });
});

describe("Device management view - autostart drift from installed/enabled", () => {
  function agentWith(serviceState: { installed: boolean; enabled: boolean; active: boolean }, desired: boolean) {
    return {
      devices: [
        {
          ...AGENT_DEVICE,
          id: "d-drift",
          name: "drift-01",
          agent: { ...AGENT_DEVICE.agent, desired_autostart: desired, service_state: { ...serviceState, last_reconcile_at: NOW - 60_000 } },
        },
      ],
    };
  }

  it("reports no drift when enabled but not running and lists not running separately", async () => {
    route(fleetHandler({ devices: agentWith({ installed: true, enabled: true, active: false }, true) }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("drift-01") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("drift-01"));
    expect(card?.textContent).not.toContain("is not in effect");
    expect(card?.querySelector('[role="status"]')).toBeNull();
    await expandDetails(card);
    expect(card?.textContent).toContain("currently in effect");
    expect(card?.textContent).toContain("Device agent service");
    expect(card?.textContent).toContain("Not running");
  });

  it("reports ineffective drift when disabled but the process is running", async () => {
    route(fleetHandler({ devices: agentWith({ installed: true, enabled: false, active: true }, true) }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("drift-01") ?? false);

    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("drift-01"));
    expect(card?.querySelector('[role="status"]')?.textContent).toContain("Start at user sign-in is set, but it is not in effect right now");
    await expandDetails(card);
    expect(card?.textContent).toContain("currently not in effect");
    expect(card?.textContent).toContain("Running");
  });
});

describe("Device management view - card layout", () => {
  it("offers the workspace as the primary action when online and explains the offline reason otherwise", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("db-02") ?? false);
    const cardOf = (name: string) => [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes(name));

    expect(buttonByText(cardOf("web-01"), "Open workspace")).toBeDefined();
    expect(buttonByText(cardOf("web-01"), "Offline reason")).toBeUndefined();

    const offline = cardOf("db-02");
    expect(offline?.textContent).not.toContain("Common causes");
    click(buttonByText(offline, "Offline reason") as HTMLButtonElement);
    expect(offline?.textContent).toContain("Common causes");
    expect(offline?.textContent).toContain("\"Enroll new device\"");
  });

  it("hides internal jargon and shows relative time with the absolute time on hover", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("web-01"));

    expect(card?.textContent).not.toContain("Revoke");
    expect(card?.textContent).not.toContain("Expected autostart");
    expect(card?.querySelector("time")?.getAttribute("title")).toBe(formatTime(AGENT_DEVICE.agent.last_seen_at));
    expect(card?.textContent).toContain("Linux");
  });

  it("shows the terminal switch meaning and a copyable address in the details, without a drift warning when consistent", async () => {
    route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("web-01"));

    expect(card?.querySelector('[role="status"]')).toBeNull();
    await expandDetails(card);
    expect(card?.textContent).toContain("Allow new terminals, files and port forwarding connections");
    expect(card?.querySelector('button[aria-label="Copy enrollment address"]')).not.toBeNull();
    expect(card?.querySelector("code")?.textContent).toBe("https://nexterm.example.com");
  });

  it("warns when autostart is switched off but the service still starts on login", async () => {
    route(
      fleetHandler({
        devices: {
          devices: [
            {
              ...AGENT_DEVICE,
              id: "d-rev",
              name: "rev-drift",
              agent: { ...AGENT_DEVICE.agent, desired_autostart: false, service_state: { installed: true, enabled: true, active: true, last_reconcile_at: NOW - 60_000 } },
            },
          ],
        },
      }),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("rev-drift") ?? false);
    const card = [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes("rev-drift"));
    expect(card?.querySelector('[role="status"]')?.textContent).toContain("Autostart is off");
  });
});

describe("Device management view - enrollment command shell quoting", () => {
  it("single-quotes semicolons and command substitutions in URL paths so the shell cannot interpret them", async () => {
    route(fleetHandler({ baseUrls: { base_urls: [{ url: "https://nexterm.example.com/mirror;v2/$(id)" }] } }));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const openButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device"));
    click(openButton as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("fleet-code-1") ?? false);

    expect(document.body.textContent).toContain(
      "--server 'https://nexterm.example.com/mirror;v2/$(id)' --code 'fleet-code-1'",
    );
  });
});

describe("Device management view - account switching isolation", () => {
  it("clears old devices and the one-time enrollment code immediately when user.id changes and ignores the old account's late response", async () => {
    const lateAdminDevices = deferred<{ ok: boolean; status: number; text: () => Promise<string> }>();
    const userDevices = {
      devices: [{ ...AGENT_DEVICE, id: "d-9", name: "user-device", owner: undefined }],
    };
    let switched = false;
    mocks.fetch.mockImplementation(async (url: string, init: RequestInit) => {
      const u = String(url);
      const method = init.method ?? "GET";
      if (u === "/fleet/devices" && method === "GET") {
        if (!switched) return lateAdminDevices.promise;
        return { ok: true, status: 200, text: async () => JSON.stringify(userDevices) };
      }
      if (u === "/fleet/base-urls" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ base_urls: BASE_URLS }) };
      }
      if (u === "/device/enroll-codes" && method === "POST") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ code: "old-admin-code", expires_at: NOW + 900_000 }) };
      }
      return { ok: false, status: 404, text: async () => JSON.stringify({ error: { code: "not_found", message: u } }) };
    });
    vi.stubGlobal("fetch", mocks.fetch);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));

    await flushUntil(() => document.body.textContent?.includes("2 addresses") ?? false);
    const openButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device"));
    click(openButton as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("old-admin-code") ?? false);

    // Simulate the AuthGate scenario: the super-admin session expires and a regular user logs in, the pane is not remounted.
    switched = true;
    act(() => {
      useAuth.setState({ user: PLAIN_USER });
    });
    await flushUntil(() => document.body.textContent?.includes("user-device") ?? false);

    expect(document.body.textContent).not.toContain("old-admin-code");
    expect(document.body.textContent).not.toContain("web-01");

    // The old account's late response arrives only now: it must not overwrite the new account's list.
    await act(async () => {
      lateAdminDevices.resolve({
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ devices: [AGENT_DEVICE] }),
      });
      await lateAdminDevices.promise;
    });
    await flush();
    await flush();
    expect(document.body.textContent).not.toContain("web-01");
    expect(document.body.textContent).toContain("user-device");
  });
});

describe("Device management view - account isolation during issuance", () => {
  it("writes neither the old account's issuance response nor its finally state after switching accounts, so the old code never appears", async () => {
    const lateIssue = deferred<{ ok: boolean; status: number; text: () => Promise<string> }>();
    let issueCalls = 0;
    mocks.fetch.mockImplementation(async (url: string, init: RequestInit) => {
      const u = String(url);
      const method = init.method ?? "GET";
      if (u === "/fleet/devices" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ devices: [AGENT_DEVICE] }) };
      }
      if (u === "/fleet/base-urls" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ base_urls: BASE_URLS }) };
      }
      if (u === "/device/enroll-codes" && method === "POST") {
        issueCalls += 1;
        if (issueCalls === 1) return lateIssue.promise;
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ code: "new-user-code", expires_at: NOW + 900_000 }),
        };
      }
      return { ok: false, status: 404, text: async () => JSON.stringify({ error: { code: "not_found", message: u } }) };
    });
    vi.stubGlobal("fetch", mocks.fetch);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device")) as HTMLButtonElement);
    await flushUntil(() => issueCalls === 1);

    // Switching to a regular user while issuance is in flight: the render-time reset has already cleared the enrollment panel and issuing.
    act(() => {
      useAuth.setState({ user: PLAIN_USER });
    });
    await flush();

    // The old account's issuance response arrives only now: it must not be written into the new account's view.
    await act(async () => {
      lateIssue.resolve({
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ code: "old-admin-code", expires_at: NOW + 900_000 }),
      });
      await lateIssue.promise;
    });
    await flush();
    await flush();
    expect(document.body.textContent).not.toContain("old-admin-code");
    expect(document.body.textContent).not.toContain("Generating");

    // The new account can reopen the enrollment panel and issue normally; issuing is not stuck by the old finally.
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Enroll a new device")) as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("new-user-code") ?? false);
    expect(document.body.textContent).not.toContain("old-admin-code");
  });
});

describe("Device management view - real-time online/offline events", () => {
  it("flips online state in real time with device://status without refetching and ignores unknown device IDs", async () => {
    const calls = route(fleetHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(DevicesView));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    const cardOf = (name: string) =>
      [...document.querySelectorAll(".nx-card")].find((c) => c.textContent?.includes(name));
    expect(cardOf("db-02")?.textContent).toContain("Offline");
    expect(cardOf("web-01")?.textContent).toContain("Online");

    const handler = mocks.deviceStatusHandlers.at(-1);
    if (!handler) throw new Error("device://status not subscribed");
    const fetchesBefore = calls.length;

    // Unknown device ID (someone else's device): ignored, no card is polluted.
    act(() => handler({ deviceId: "d-x", online: true }));
    await flush();
    expect(cardOf("db-02")?.textContent).toContain("Offline");

    // db-02 comes online: the status flips immediately, the offline action disappears, no list request is fired.
    act(() => handler({ deviceId: "d-2", online: true }));
    await flush();
    expect(cardOf("db-02")?.textContent).toContain("Online");
    expect(buttonByText(cardOf("db-02"), "Open workspace")).toBeUndefined();
    expect(buttonByText(cardOf("db-02"), "Offline reason")).toBeUndefined();
    expect(calls.length).toBe(fetchesBefore);

    // web-01 goes offline: the status turns offline, the workspace button is replaced by the offline-reason action, and again no list request is fired.
    act(() => handler({ deviceId: "d-1", online: false }));
    await flush();
    const webCard = cardOf("web-01");
    expect(webCard?.textContent).toContain("Offline");
    expect(buttonByText(webCard, "Open workspace")).toBeUndefined();
    expect(buttonByText(webCard, "Offline reason")).toBeDefined();
    expect(calls.length).toBe(fetchesBefore);
  });
});
