/** @vitest-environment jsdom */
// SHARE158 interaction tests: regular owner and super admin share the same creation path (recipient_username exact username,
// no /admin/users access), state rendering for host shares, creation (read-only default / explicit read-write /
// bounded TTL / username trim / inline errors for invalid and disabled recipients), revoke confirmation, no legacy public-link section or creation entry,
// and account-switch isolation (late responses never write into the new account).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, deferred, flush, flushUntil, chooseSelectOption, mountWithClient, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    fetch: vi.fn(),
    ask: vi.fn(),
  };
});

vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));

import { ShareCard } from "../../features/settings/ShareCard";
import { useAuth } from "../../features/auth/store";

const NOW = Date.now();

const SUPERADMIN = {
  id: "u-root",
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

const ALICE = { ...SUPERADMIN, id: "u-alice", username: "alice", role: "user" as const };

const AGENT_INFO = {
  platform: "linux",
  app_version: "0.2.2",
  desired_autostart: true,
  terminal_enabled: true,
  current_url: "https://nexterm.example.com",
  service_state: { installed: true, enabled: true, active: true, last_reconcile_at: NOW - 60_000 },
  last_seen_at: NOW - 30_000,
};

const DAEMON_DEVICE = {
  id: "d-1",
  name: "web-01",
  kind: "agent",
  created_at: NOW - 86400_000,
  last_seen_at: NOW - 30_000,
  revoked_at: 0,
  owner: { id: "u-root", username: "root" },
  agent: AGENT_INFO,
};

const DAEMON_DEVICE_2 = {
  ...DAEMON_DEVICE,
  id: "d-2",
  name: "web-02",
  owner: { id: "u-alice", username: "alice" },
};

const TERMINAL_OFF_DEVICE = {
  ...DAEMON_DEVICE,
  id: "d-5",
  name: "db-05",
  agent: { ...AGENT_INFO, terminal_enabled: false },
};

const NO_AGENT_DEVICE = {
  id: "d-3",
  name: "browser-01",
  kind: "browser",
  created_at: NOW - 3600_000,
  last_seen_at: NOW - 60_000,
  revoked_at: 0,
};

const REVOKED_DEVICE = { ...DAEMON_DEVICE, id: "d-4", name: "old-laptop", revoked_at: NOW - 3600_000 };

const DEVICES = [DAEMON_DEVICE, DAEMON_DEVICE_2, TERMINAL_OFF_DEVICE, NO_AGENT_DEVICE, REVOKED_DEVICE];

const SHARE_GRANTED = {
  id: "hs-1",
  owner_id: "u-root",
  owner_username: "root",
  device_id: "d-1",
  recipient_id: "u-alice",
  recipient_username: "alice",
  permission: "read",
  created_at: NOW - 3600_000,
  expires_at: NOW + 3600_000,
};

const SHARE_RECEIVED = {
  id: "hs-2",
  owner_id: "u-alice",
  owner_username: "alice",
  device_id: "d-2",
  recipient_id: "u-root",
  recipient_username: "root",
  permission: "read_write",
  created_at: NOW - 7200_000,
  expires_at: NOW + 7200_000,
};

const SHARE_THIRD = {
  ...SHARE_GRANTED,
  id: "hs-3",
  owner_id: "u-alice",
  owner_username: "alice",
  recipient_id: "u-carol",
  recipient_username: "carol",
};

const SHARE_REVOKED = { ...SHARE_GRANTED, id: "hs-4", revoked_at: NOW - 600_000 };
const SHARE_EXPIRED = { ...SHARE_GRANTED, id: "hs-5", expires_at: NOW - 60_000 };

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

function shareHandler(overrides?: {
  devices?: unknown;
  shares?: unknown;
  create?: { status?: number; payload: unknown };
}) {
  return (url: string, method: string): { status?: number; payload: unknown } => {
    if (url === "/fleet/devices" && method === "GET") {
      return { payload: overrides?.devices ?? { devices: DEVICES } };
    }
    if (url === "/share/host-shares" && method === "GET") {
      return {
        payload:
          overrides?.shares ??
          ({ shares: [SHARE_GRANTED, SHARE_RECEIVED, SHARE_THIRD, SHARE_REVOKED, SHARE_EXPIRED] } as unknown),
      };
    }
    if (url === "/share/host-shares" && method === "POST") {
      return { status: overrides?.create?.status ?? 200, payload: overrides?.create?.payload ?? { id: "hs-new" } };
    }
    if (/\/revoke$/.test(url) && method === "POST") return { payload: { ok: true } };
    return { status: 404, payload: { error: { code: "not_found", message: url } } };
  };
}

// selectOptionLabels opens the shared Select named by label, reads its option labels and closes it again.
function selectOptionLabels(label: string): string[] {
  const trigger = document.querySelector<HTMLElement>(`button[aria-label="${label}"]`);
  if (!trigger) throw new Error(`Select not found: ${label}`);
  click(trigger);
  const labels = [...document.querySelectorAll(`[role="listbox"][aria-label="${label}"] [role="option"]`)].map((option) => option.textContent?.trim() ?? "");
  click(trigger);
  return labels;
}

let mounted: MountedView | undefined;

function seedUser(user: typeof SUPERADMIN | typeof ALICE | null, auth: "on" | "off" | "loopback" = "on") {
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth },
    user,
    dek: null,
    gate: "ready",
    pendingRecoveryKey: null,
    error: null,
  });
}

function shareCard(): HTMLElement | undefined {
  return [...document.querySelectorAll<HTMLElement>(".nx-card")].find((c) =>
    c.textContent?.includes("Host sharing"),
  );
}

function shareRefreshEnabled(): boolean {
  return [...document.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Refresh")?.disabled === false;
}

async function waitForShareRefresh(calls: RecordedCall[], expectedRound = 2): Promise<void> {
  await flushUntil(() =>
    ["/fleet/devices", "/share/host-shares"].every(
      (url) => calls.filter((call) => call.method === "GET" && call.url === url).length >= expectedRound,
    ) && shareRefreshEnabled(),
  );
}

function recipientInput(): HTMLInputElement {
  const input = [...document.querySelectorAll<HTMLInputElement>(".nx-card input:not([type=checkbox])")].find((i) =>
    i.placeholder?.includes("Recipient's username"),
  );
  if (!input) throw new Error("recipient username input not found");
  return input;
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

describe("ShareCard creation entry and roles", () => {
  it("gives superadmins and regular users a creation entry, lists only enrolled devices, and never calls /admin/users", async () => {
    const calls = route(shareHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    expect(document.body.textContent).toContain("New host share");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);

    expect(document.querySelector('button[aria-label="Share host"]')).not.toBeNull();
    // Only enrolled devices (device agent installed, terminal enabled, not revoked) can be shared
    expect(selectOptionLabels("Share host")).toEqual(["Choose hosts", "web-01", "web-02"]);
    expect(recipientInput()).toBeDefined();
    expect(calls.some((c) => c.url === "/admin/users")).toBe(false);
    mounted.unmount();

    // Regular user: the same creation entry (the server filters the device list by role; here only alice's devices are returned)
    const plainCalls = route(shareHandler({ devices: { devices: [DAEMON_DEVICE_2] } }));
    seedUser(ALICE);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-02") ?? false);
    expect(document.body.textContent).toContain("New host share");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    expect(selectOptionLabels("Share host")).toEqual(["Choose hosts", "web-02"]);
    expect(plainCalls.some((c) => c.url === "/admin/users")).toBe(false);
  });

  it("shows only the guidance card when logged out, with no buttons or share/device requests and the sole login entry in the account card", async () => {
    const calls = route(shareHandler());
    seedUser(null);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("After signing in, you can share enrolled managed devices with other registered users.") ?? false);

    expect(mounted.container.querySelectorAll("button").length).toBe(0);
    expect(calls.filter((c) => c.url.startsWith("/share") || c.url.startsWith("/fleet") || c.url.startsWith("/admin"))).toHaveLength(0);
  });
});

describe("ShareCard auth=off/on/loopback", () => {
  it("auth=off reports disabled accounts and unavailable sharing with no buttons, dead login promise, or share/device requests", async () => {
    const calls = route(shareHandler());
    seedUser(null, "off");
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Accounts are off on this server") ?? false);

    const text = document.body.textContent ?? "";
    expect(text).toContain("Accounts are off on this server (--auth=off), so terminal sharing is unavailable");
    expect(text).not.toContain("After signing in, you can share enrolled managed devices with other registered users.");
    expect(mounted.container.querySelectorAll("button").length).toBe(0);
    expect(calls.filter((c) => c.url.startsWith("/share") || c.url.startsWith("/fleet") || c.url.startsWith("/admin"))).toHaveLength(0);
  });

  it("auth=off renders the disabled state without requests even with a stale session, then restores loading and entries after switching to auth=on", async () => {
    const calls = route(shareHandler());
    seedUser(SUPERADMIN, "off");
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("terminal sharing is unavailable") ?? false);

    expect(document.body.textContent).not.toContain("New host share");
    expect(mounted.container.querySelectorAll("button").length).toBe(0);
    await flush();
    await flush();
    expect(calls.filter((c) => c.url.startsWith("/share") || c.url.startsWith("/fleet") || c.url.startsWith("/admin"))).toHaveLength(0);
    expect(document.body.textContent).toContain("terminal sharing is unavailable");

    await act(async () => {
      seedUser(SUPERADMIN, "on");
      await flush();
    });
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    await waitForShareRefresh(calls, 1);
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "GET /fleet/devices",
      "GET /share/host-shares",
    ]);
    expect(document.body.textContent).toContain("New host share");
  });

  it("keeps the login guidance unchanged for logged-out auth=on", async () => {
    const calls = route(shareHandler());
    seedUser(null, "on");
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("After signing in, you can share enrolled managed devices with other registered users.") ?? false);

    expect(document.body.textContent).not.toContain("terminal sharing is unavailable");
    expect(mounted.container.querySelectorAll("button").length).toBe(0);
    expect(calls.filter((c) => c.url.startsWith("/share") || c.url.startsWith("/fleet") || c.url.startsWith("/admin"))).toHaveLength(0);
  });

  it("keeps the login guidance unchanged for logged-out loopback mode", async () => {
    const calls = route(shareHandler());
    seedUser(null, "loopback");
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("After signing in, you can share enrolled managed devices with other registered users.") ?? false);

    expect(document.body.textContent).not.toContain("terminal sharing is unavailable");
    expect(mounted.container.querySelectorAll("button").length).toBe(0);
    expect(calls.filter((c) => c.url.startsWith("/share") || c.url.startsWith("/fleet") || c.url.startsWith("/admin"))).toHaveLength(0);
  });
});

describe("ShareCard lists and states", () => {
  it("renders device names, direction, permission, state, and expiry for host shares", async () => {
    route(shareHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Share with alice") ?? false);

    const text = document.body.textContent ?? "";
    expect(text).toContain("5 host shares");
    expect(text).not.toContain("Legacy link");
    expect(text).toContain('For public access, use "Preview link" in a terminal.');
    expect(text).toContain("Share with alice");
    expect(text).toContain("From alice");
    expect(text).toContain("alice shared with carol");
    expect(text).toContain("Read-only");
    expect(text).toContain("Read-write");
    expect(text).toContain("Valid");
    expect(text).toContain("Revoked");
    expect(text).toContain("Expired");
    expect(text).toContain("open new terminals on enrolled managed devices through the device agent");
    expect(text.match(/host passwords or private keys/g)).toHaveLength(1);
  });

  it("shows empty states, load errors with retry, and the offline reason when disconnected", async () => {
    route(shareHandler({ shares: { shares: [] }}));
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("No host shares yet.") ?? false);
    expect(document.body.textContent).not.toContain("Legacy link");
    expect(document.body.textContent).toContain('"Preview link"');
    mounted.unmount();

    route(() => ({ status: 500, payload: { error: { code: "internal", message: "Database error: disk I/O error" } } }));
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Could not load share data") ?? false);
    expect(document.body.textContent).toContain("Database error: disk I/O error");
    mounted.unmount();

    mocks.fetch.mockRejectedValue(new Error("connect ECONNREFUSED"));
    vi.stubGlobal("fetch", mocks.fetch);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Cannot connect to the server") ?? false);
    expect(document.body.textContent).toContain("Could not load share data");
  });
});

describe("ShareCard host-share creation", () => {
  it("defaults to read-only for 24 hours, trims the username, submits snake_case fields, and refreshes the list", async () => {
    const calls = route(shareHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    chooseSelectOption(document, "Share host", "web-01");
    setInputValue(recipientInput(), "  alice  ");
    // The default lifetime is 24 hours, and every offered lifetime is within the server-side 1 minute - 30 day bounds.
    expect(document.querySelector('button[aria-label="Share validity"]')?.textContent).toContain("24 hours");
    expect(selectOptionLabels("Share validity")).toEqual(["1 hour", "6 hours", "24 hours", "7 days", "30 days"]);
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() => calls.some((c) => c.url === "/share/host-shares" && c.method === "POST"));

    const create = calls.find((c) => c.url === "/share/host-shares" && c.method === "POST");
    expect(create?.body).toEqual({ device_id: "d-1", recipient_username: "alice", write: false, ttl_ms: 86_400_000 });
    await flushUntil(() => calls.filter((c) => c.url === "/share/host-shares" && c.method === "GET").length >= 2);
    expect(document.querySelector('button[aria-label="Share host"]')).toBeNull();
  });

  it("creates a share as a regular user with recipient_username under the same contract as a superadmin", async () => {
    const calls = route(shareHandler({ devices: { devices: [DAEMON_DEVICE_2] } }));
    seedUser(ALICE);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-02") ?? false);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    chooseSelectOption(document, "Share host", "web-02");
    setInputValue(recipientInput(), "root");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() => calls.some((c) => c.url === "/share/host-shares" && c.method === "POST"));

    const create = calls.find((c) => c.url === "/share/host-shares" && c.method === "POST");
    expect(create?.body).toEqual({ device_id: "d-2", recipient_username: "root", write: false, ttl_ms: 86_400_000 });
    expect(calls.some((c) => c.url === "/admin/users")).toBe(false);
    await waitForShareRefresh(calls);
  });

  it("submits write=true and a seven-day ttl_ms when read-write access is explicitly selected", async () => {
    const calls = route(shareHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    chooseSelectOption(document, "Share host", "web-01");
    setInputValue(recipientInput(), "alice");
    chooseSelectOption(document, "Share validity", "7 days");
    const checkbox = [...document.querySelectorAll('input[type="checkbox"]')].find((i) =>
      i.closest("label")?.textContent?.includes("Allow read and write"),
    ) as HTMLInputElement;
    expect(checkbox.checked).toBe(false);
    click(checkbox);
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() => calls.some((c) => c.url === "/share/host-shares" && c.method === "POST"));

    const create = calls.find((c) => c.url === "/share/host-shares" && c.method === "POST");
    expect(create?.body).toEqual({ device_id: "d-1", recipient_username: "alice", write: true, ttl_ms: 604_800_000 });
    await waitForShareRefresh(calls);
  });

  it("shows inline not_found for an invalid username and forbidden for a disabled recipient", async () => {
    const calls = route(
      shareHandler({ create: { status: 404, payload: { error: { code: "not_found", message: "not found: user" } } } }),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    chooseSelectOption(document, "Share host", "web-01");
    setInputValue(recipientInput(), "no-such-user");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("not found: user") ?? false);
    mounted.unmount();

    route(
      shareHandler({ create: { status: 403, payload: { error: { code: "forbidden", message: "recipient account is unavailable" } } } }),
    );
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    chooseSelectOption(document, "Share host", "web-01");
    setInputValue(recipientInput(), "bob");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("recipient account is unavailable") ?? false);
    expect(calls.filter((c) => c.url === "/share/host-shares" && c.method === "POST").length).toBeGreaterThanOrEqual(1);
  });

  it("shows an inline error when the device agent is offline", async () => {
    const calls = route(
      shareHandler({ create: { status: 503, payload: { error: { code: "disconnected", message: "device agent offline" } } } }),
    );
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("web-01") ?? false);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    chooseSelectOption(document, "Share host", "web-01");
    setInputValue(recipientInput(), "alice");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("device agent offline") ?? false);
    expect(calls.some((c) => c.url === "/share/host-shares" && c.method === "POST")).toBe(true);
  });
});

describe("ShareCard revocation", () => {
  it("requires confirmation before revoking a host share, then POSTs and refreshes; revoked rows no longer offer revoke", async () => {
    const calls = route(shareHandler());
    mocks.ask.mockResolvedValue(true);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Share with alice") ?? false);

    const card = shareCard();
    const row = [...(card?.querySelectorAll("div.border-b") ?? [])].find((d) => d.textContent?.includes("Share with alice") && !d.textContent?.includes("Revoked"));
    const revokeButton = [...(row?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === "Revoke");
    click(revokeButton as HTMLButtonElement);
    await flushUntil(() => calls.some((c) => c.url === "/share/host-shares/hs-1/revoke"));

    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("alice");
    await flushUntil(() => calls.filter((c) => c.url === "/share/host-shares" && c.method === "GET").length >= 2);

    // hs-4 is revoked: no revoke button in the row anymore
    const revokedRow = [...(card?.querySelectorAll("div.border-b") ?? [])].find((d) => d.textContent?.includes("Share with alice") && d.textContent?.includes("Revoked"));
    expect(revokedRow).toBeDefined();
    expect([...(revokedRow?.querySelectorAll("button") ?? [])].some((b) => b.textContent?.trim() === "Revoke")).toBe(false);
  });

  it("does not send a revoke request when confirmation is canceled", async () => {
    const calls = route(shareHandler());
    mocks.ask.mockResolvedValue(false);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Share with alice") ?? false);

    const card = shareCard();
    const row = [...(card?.querySelectorAll("div.border-b") ?? [])].find((d) => d.textContent?.includes("Share with alice") && !d.textContent?.includes("Revoked"));
    click([...(row?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === "Revoke") as HTMLButtonElement);
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    await flush();

    expect(calls.some((c) => c.url.includes("/revoke"))).toBe(false);
  });

});

describe("ShareCard account isolation while confirmation is open", () => {
  it("does not revoke the old host share after switching accounts while its confirmation is open", async () => {
    const calls = route(shareHandler());
    const dialog = deferred<boolean>();
    mocks.ask.mockReturnValue(dialog.promise);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Share with alice") ?? false);

    const card = shareCard();
    const row = [...(card?.querySelectorAll("div.border-b") ?? [])].find((d) => d.textContent?.includes("Share with alice") && !d.textContent?.includes("Revoked"));
    click([...(row?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === "Revoke") as HTMLButtonElement);
    await flushUntil(() => mocks.ask.mock.calls.length === 1);

    // The confirm dialog is still open: switch to a regular user, confirm only afterwards - the old account's revoke must not be fired.
    await act(async () => {
      seedUser(ALICE);
      await flush();
    });
    await waitForShareRefresh(calls);
    await act(async () => {
      dialog.resolve(true);
      await flush();
    });

    expect(calls.some((c) => c.url.includes("/revoke"))).toBe(false);
  });
});

describe("ShareCard has no legacy public-link section", () => {
  it("has no legacy section, creation entry, session ID input, or token display", async () => {
    route(shareHandler());
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("Share with alice") ?? false);

    const card = shareCard();
    expect(card).toBeDefined();
    expect(card?.textContent).not.toContain("Legacy link");
    const buttons = [...(card?.querySelectorAll("button") ?? [])].map((b) => b.textContent ?? "");
    expect(buttons.some((t) => t.includes("Create link") || t.includes("New link") || t.includes("Generate link"))).toBe(false);
    expect(card?.textContent?.toLowerCase()).not.toContain("token");

    // With the creation form open, the only free-text input in the card is the recipient username (no forged session_id entry)
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    const freeText = [...(card?.querySelectorAll<HTMLInputElement>("input:not([type=checkbox])") ?? [])];
    expect(freeText.length).toBe(1);
    expect(freeText[0]?.placeholder).toContain("Recipient's username");
  });
});

describe("ShareCard account-switch isolation", () => {
  it("clears old shares immediately after user.id changes and never lets late responses from the old account overwrite the new account", async () => {
    const lateAdminShares = deferred<{ ok: boolean; status: number; text: () => Promise<string> }>();
    let switched = false;
    mocks.fetch.mockImplementation(async (url: string, init: RequestInit) => {
      const u = String(url);
      const method = init.method ?? "GET";
      if (u === "/share/host-shares" && method === "GET") {
        if (!switched) return lateAdminShares.promise;
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({ shares: [{ ...SHARE_GRANTED, id: "hs-9", owner_id: "u-alice", owner_username: "alice", recipient_id: "u-carol", recipient_username: "carol" }] }),
        };
      }
      if (u === "/fleet/devices" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ devices: DEVICES }) };
      }
      return { ok: false, status: 404, text: async () => JSON.stringify({ error: { code: "not_found", message: u } }) };
    });
    vi.stubGlobal("fetch", mocks.fetch);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("New host share") !== null);

    // The old account's list is still in flight before the switch: simulate the AuthGate scenario switching to a regular user, the card is not remounted.
    await act(async () => {
      switched = true;
      seedUser(ALICE);
      await flush();
    });
    await flushUntil(() => document.body.textContent?.includes("Share with carol") === true && shareRefreshEnabled());

    // The old account's late response arrives only now: it must not overwrite the new account's list.
    await act(async () => {
      lateAdminShares.resolve({
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ shares: [SHARE_GRANTED] }),
      });
      await flush();
    });
    expect(document.body.textContent).not.toContain("Share with alice");
    expect(document.body.textContent).toContain("Share with carol");
  });

  it("discards an old create response after an account switch without blocking creation for the new account", async () => {
    const lateCreate = deferred<{ ok: boolean; status: number; text: () => Promise<string> }>();
    let createCalls = 0;
    mocks.fetch.mockImplementation(async (url: string, init: RequestInit) => {
      const u = String(url);
      const method = init.method ?? "GET";
      if (u === "/fleet/devices" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ devices: DEVICES }) };
      }
      if (u === "/share/host-shares" && method === "GET") {
        return { ok: true, status: 200, text: async () => JSON.stringify({ shares: [] }) };
      }
      if (u === "/share/host-shares" && method === "POST") {
        createCalls += 1;
        if (createCalls === 1) return lateCreate.promise;
        return { ok: true, status: 200, text: async () => JSON.stringify({ id: "hs-new-2" }) };
      }
      return { ok: false, status: 404, text: async () => JSON.stringify({ error: { code: "not_found", message: u } }) };
    });
    vi.stubGlobal("fetch", mocks.fetch);
    seedUser(SUPERADMIN);
    mounted = mountWithClient(createElement(ShareCard));
    await flushUntil(() => document.body.textContent?.includes("No host shares yet.") ?? false);

    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    chooseSelectOption(document, "Share host", "web-01");
    setInputValue(recipientInput(), "alice");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() => createCalls === 1);

    // Switching to a regular user while creation is in flight: the render-time reset has already cleared the form and creating.
    await act(async () => {
      seedUser(ALICE);
      await flush();
    });
    await flushUntil(() => !document.body.textContent?.includes("Creating…") && shareRefreshEnabled());
    expect(document.body.textContent).not.toContain("Creating…");

    // The old account's creation response arrives only now: it must not trigger the old account's refresh or any write.
    await act(async () => {
      lateCreate.resolve({ ok: true, status: 200, text: async () => JSON.stringify({ id: "hs-old" }) });
      await flush();
    });
    expect(document.body.textContent).not.toContain("hs-old");

    // Switching back to super admin and creating again: creating is not stuck by the old finally.
    await act(async () => {
      seedUser(SUPERADMIN);
      await flush();
    });
    await flushUntil(() => document.body.textContent?.includes("New host share") === true && shareRefreshEnabled());
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("New host share")) as HTMLButtonElement);
    // Wait for the device list to be ready before selecting, so an empty list does not swallow the choice.
    await flushUntil(
      () => document.querySelector('button[aria-label="Share host"]') !== null && selectOptionLabels("Share host").includes("web-01"),
    );
    chooseSelectOption(document, "Share host", "web-01");
    setInputValue(recipientInput(), "alice");
    click([...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Create share") as HTMLButtonElement);
    await flushUntil(() =>
      createCalls === 2 && document.querySelector('button[aria-label="Share host"]') === null && shareRefreshEnabled(),
    );
    expect(createCalls).toBe(2);
  });
});
