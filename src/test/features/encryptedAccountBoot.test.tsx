/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { flush, flushUntil } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return { roots: [] as Array<{ unmount: () => void }> };
});

// The workspace is a heavy leaf; these tests are about when the page starts it, and what it sent before.
vi.mock("../../app/App", () => ({ default: () => createElement("div", { "data-testid": "workspace" }) }));
vi.mock("react-dom/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react-dom/client")>();
  const createRoot: typeof actual.createRoot = (container) => {
    const root = actual.createRoot(container);
    mocks.roots.push(root);
    return root;
  };
  return { ...actual, default: { ...actual, createRoot } };
});

let sent: string[] = [];
let mode = "";

function answer(line: string): { status: number; body: unknown } {
  if (line === "GET /auth/status") return { status: 200, body: { initialized: true, registration_open: false, auth: "on" } };
  if (line === "GET /auth/me") {
    return { status: 200, body: {
      user: { id: "u-1", username: "alice", display_name: "", role: "user", state: "active", must_change_password: false, mfa_enabled: false, created_at: 1, updated_at: 1, last_login_at: 1 },
      csrf_token: "csrf-1", session_tag: "tag-1", mfa_required: false, ...(mode ? { e2ee_mode: mode } : {}),
    } };
  }
  if (line === "GET /auth/devices") return { status: 200, body: { devices: [] } };
  if (line === "GET /auth/sessions") return { status: 200, body: { sessions: [] } };
  if (line === "GET /auth/totp") return { status: 200, body: { enabled: false, pending: false, mfa_required: false, recovery_codes_left: 0 } };
  if (line === "GET /auth/preferences") return { status: 200, body: { defaults: {}, overrides: {}, effective: {} } };
  return { status: 200, body: { ok: true, data: null } };
}

async function loadPage(): Promise<void> {
  document.body.innerHTML = '<div id="root"></div>';
  vi.resetModules();
  await act(async () => {
    await import("../../appMain");
    await flush();
  });
}

beforeEach(() => {
  sent = [];
  mode = "";
  localStorage.clear();
  sessionStorage.clear();
  vi.stubGlobal("WebSocket", class {
    constructor(url: string) {
      sent.push(`WS ${new URL(url).pathname}`);
    }
    addEventListener() {}
    close() {}
  });
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    const line = `${init.method ?? "GET"} ${url}`;
    sent.push(line);
    const { status, body } = answer(line);
    return new Response(JSON.stringify(body), { status });
  });
});

afterEach(async () => {
  await act(async () => {
    for (const root of mocks.roots.splice(0)) root.unmount();
  });
  vi.unstubAllGlobals();
});

describe("loading the web page", () => {
  it("starts no workspace for a live session of an encrypted account", async () => {
    mode = "active";
    await loadPage();
    await flushUntil(() => sent.includes("GET /auth/devices"));
    await act(async () => {
      await vi.dynamicImportSettled();
    });
    await flush();
    expect(document.querySelector("[data-testid=encrypted-account-page]")).not.toBeNull();
    expect(document.querySelector("[data-testid=workspace]")).toBeNull();
    expect([...new Set(sent)].sort()).toEqual(["GET /auth/devices", "GET /auth/me", "GET /auth/sessions", "GET /auth/status", "GET /auth/totp", "GET /share/transcripts"]);
  }, 20000);

  it("starts the workspace for a live session of an ordinary account", async () => {
    await loadPage();
    await flushUntil(() => document.querySelector("[data-testid=workspace]") !== null);
    expect(document.querySelector("[data-testid=encrypted-account-page]")).toBeNull();
    // Development mode runs effects twice, so repeated requests do not count here.
    expect([...new Set(sent)].slice(0, 2)).toEqual(["GET /auth/status", "GET /auth/me"]);
    expect(sent).toEqual(expect.arrayContaining(["GET /auth/preferences", "WS /ws/events", "POST /rpc"]));
  }, 20000);
});
