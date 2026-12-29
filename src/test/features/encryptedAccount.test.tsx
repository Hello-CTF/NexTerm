/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { flush, flushUntil, mountWithClient, setInputValue, type MountedView } from "./reactTestUtils";

vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
});

// Real argon2id takes seconds per run; the envelopes are opaque to these tests.
vi.mock("../../features/auth/crypto", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../features/auth/crypto")>();
  return {
    ...original,
    generateDEK: vi.fn(() => new Uint8Array(32).fill(9)),
    wrapDEKWithPassword: vi.fn(async () => ({ envelope: new Uint8Array(60), salt: new Uint8Array(16), params: "{}" })),
    wrapDEKWithRecovery: vi.fn(async () => new Uint8Array(60)),
    recoveryKeyHash: vi.fn(async () => "hash-1"),
    unwrapDEKWithPassword: vi.fn(async () => new Uint8Array(32).fill(9)),
  };
});

import { WebRoot } from "../../app/WebRoot";
import { isAppLocked, lockApp, unlockApp } from "../../app/appLockState";
import { useUi } from "../../app/store";
import { generateDEK } from "../../features/auth/crypto";
import { useAuth } from "../../features/auth/store";
import { call } from "../../ipc/commands";
import { setCsrfToken } from "../../ipc/authApi";
import { setWorkspaceClosed } from "../../ipc/encryptedAccount";
import { subscribeEvent } from "../../ipc/webTransport";

const CLOSED = "This feature is not available on the server for an end-to-end encrypted account. Use the NexTerm app instead.";
const NEEDS_UPDATE = "This account is end-to-end encrypted and needs NexTerm 2.1 or newer. Update NexTerm on this device.";
const DEK_KEY = "nexterm.sessionDek.v1.u-1";

interface Sent {
  line: string;
  headers: Record<string, string>;
  body: Record<string, unknown> | undefined;
}

// A server with one account, answering like internal/server does for the routes this page uses.
const server = {
  auth: "on",
  mode: "" as string,
  signedIn: false,
  session: 1,
  totp: false,
  mfaRequired: false,
  state: "active",
  role: "user",
  hasDek: true,
  links: [] as Record<string, unknown>[],
  linksFail: false,
  sent: [] as Sent[],
};

const refuse = (status: number, code: string, message: string) => ({ status, body: { ok: false, error: { code, message } } });
const ok = (body: unknown = { ok: true }) => ({ status: 200, body });

function sessionView() {
  return {
    user: {
      id: "u-1", username: "alice", display_name: "Alice", role: server.role, state: server.state, must_change_password: false,
      mfa_enabled: server.totp, created_at: 1, updated_at: 1, last_login_at: 1,
    },
    csrf_token: `csrf-${server.session}`,
    session_tag: `tag-${server.session}`,
    mfa_required: server.mfaRequired,
    ...(server.mode ? { e2ee_mode: server.mode } : {}),
  };
}

function signIn() {
  server.signedIn = true;
  server.session += 1;
  return ok(sessionView());
}

function answer({ line, headers }: Sent): { status: number; body: unknown } {
  if (line === "GET /auth/status") return ok({ initialized: true, registration_open: false, auth: server.auth, e2ee: 1 });
  if (line === "POST /auth/recovery/reset") return server.mode ? refuse(403, "forbidden", NEEDS_UPDATE) : ok();
  if (line === "POST /auth/login" || line === "POST /auth/totp/login" || line === "POST /auth/platform-session") {
    if (server.mode && headers["X-NexTerm-E2EE"] !== "1") return refuse(403, "forbidden", NEEDS_UPDATE);
    if (line === "POST /auth/login" && server.totp) return ok({ mfa_required: true, ticket: "ticket-1", expires_at: 1 });
    return signIn();
  }
  if (!server.signedIn) return refuse(401, "forbidden", "The session is invalid or missing; sign in again");
  switch (line) {
    case "GET /auth/me":
      return ok(sessionView());
    case "GET /auth/dek":
      if (server.mode) return refuse(403, "forbidden", NEEDS_UPDATE);
      return server.hasDek
        ? ok({ dek_envelope: "", kdf_salt: "", kdf_params: "{}", recovery_envelope: "", recovery_hash: "" })
        : refuse(404, "not_found", "No data key");
    case "GET /auth/preferences":
      return server.mode ? refuse(403, "forbidden", CLOSED) : ok({ defaults: {}, overrides: {}, effective: {} });
    case "POST /rpc":
      return server.mode ? refuse(403, "forbidden", CLOSED) : ok({ ok: true, data: [] });
    case "POST /auth/logout":
    case "POST /auth/logout-all":
      server.signedIn = false;
      return ok();
    case "POST /auth/password":
      server.state = "active";
      return ok();
    case "GET /auth/totp":
      return ok({ enabled: server.totp, pending: false, mfa_required: server.mfaRequired, recovery_codes_left: 8 });
    case "POST /auth/totp/setup":
      return ok({ secret: "SECRETKEY", otpauth_uri: "otpauth://totp/x" });
    case "POST /auth/totp/confirm":
      server.totp = true;
      return ok({ recovery_codes: ["code-1"] });
    case "GET /auth/sessions":
      return ok({ sessions: [
        { id: "s-1", name: "Browser", origin: "192.0.2.1", created_at: 1, last_seen_at: 1, expires_at: 2, current: true },
        { id: "s-2", name: "NexTerm desktop", origin: "192.0.2.2", created_at: 1, last_seen_at: 1, expires_at: 2, current: false },
      ] });
    case "GET /auth/devices":
      return ok({ devices: [{ id: "d-1", name: "laptop", kind: "desktop", created_at: 1, last_seen_at: 1, revoked_at: 0 }] });
    case "GET /share/transcripts":
      return server.linksFail ? refuse(500, "internal", "The share is temporarily unavailable") : ok({ links: server.links });
    case "GET /admin/users":
      return ok({ users: [sessionView().user] });
    case "GET /admin/settings":
      return ok({ registration_open: false, mfa_required: false, mcp_available: true, mcp_enabled: true });
    case "GET /admin/mcp/tokens":
      return ok({ tokens: [] });
    default:
      if (/^POST \/share\/transcripts\/[^/]+\/revoke$/.test(line)) {
        const link = server.links.find((item) => line.includes(`/${String(item.id)}/`));
        if (!link || headers["X-NexTerm-CSRF"] !== `csrf-${server.session}`) return refuse(403, "forbidden", "CSRF");
        link.revoked_at = Date.now();
        return ok();
      }
      return line.startsWith("DELETE /auth/") ? ok() : refuse(404, "not_found", line);
  }
}

class FakeWebSocket {
  static opened: string[] = [];
  onclose: (() => void) | null = null;
  constructor(url: string) {
    FakeWebSocket.opened.push(url);
  }
  addEventListener() {}
  close() {}
}

let view: MountedView | undefined;
const startWorkspace = vi.fn(async () => {});
const reloadPage = vi.fn();

const sentLines = () => server.sent.map((request) => request.line);
const sentTo = (line: string) => server.sent.filter((request) => request.line === line);
const workspaceShown = () => document.querySelector("[data-testid=workspace]") !== null;
const accountPage = () => document.querySelector<HTMLElement>("[data-testid=encrypted-account-page]");

function openPage(): void {
  view = mountWithClient(createElement(WebRoot, {
    startWorkspace,
    reloadPage,
    workspace: createElement("div", { "data-testid": "workspace" }),
  }));
}

function button(label: string, scope: ParentNode = document): HTMLButtonElement {
  const found = [...scope.querySelectorAll("button")].find((element) => element.textContent?.trim() === label);
  if (!found) throw new Error(`no button "${label}"`);
  return found;
}

async function press(label: string, scope?: ParentNode): Promise<void> {
  act(() => button(label, scope).click());
  await flush();
}

function card(title: string): HTMLElement {
  const found = [...document.querySelectorAll<HTMLElement>("section.nx-card")].find((element) => element.querySelector(".nx-card-title")?.textContent === title);
  if (!found) throw new Error(`no card "${title}"`);
  return found;
}

const input = (selector: string) => document.querySelector<HTMLInputElement>(selector)!;

async function submitSignIn(): Promise<void> {
  await flushUntil(() => document.querySelector("input[autocomplete=username]") !== null);
  setInputValue(input("input[autocomplete=username]"), "alice");
  setInputValue(input("input[autocomplete=current-password]"), "pw-123456");
  await press("Sign in");
}

async function openAccountPage(): Promise<void> {
  server.signedIn = true;
  openPage();
  await flushUntil(() => accountPage()?.textContent?.includes("laptop") === true);
}

async function openWorkspace(): Promise<void> {
  server.signedIn = true;
  // Earlier tests held a token in this module, so a new one would count as a changed session, unlike in a fresh page.
  setCsrfToken(`csrf-${server.session}`, `tag-${server.session}`);
  sessionStorage.setItem(DEK_KEY, btoa("k".repeat(32)));
  openPage();
  await flushUntil(workspaceShown);
  server.sent = [];
  FakeWebSocket.opened = [];
}

function expectNoWorkspaceAccess(): void {
  const forbidden = sentLines().filter((line) => !/ \/(auth|admin)\/| \/share\/transcripts$/.test(line) || /\/auth\/(dek|preferences)/.test(line));
  expect(forbidden).toEqual([]);
  expect(FakeWebSocket.opened).toEqual([]);
  expect(startWorkspace).not.toHaveBeenCalled();
  expect(workspaceShown()).toBe(false);
}

function expectNoKey(): void {
  expect(useAuth.getState().dek).toBeNull();
  expect(useAuth.getState().pendingRecoveryKey).toBeNull();
  expect(Object.keys(sessionStorage).filter((key) => key.includes("Dek"))).toEqual([]);
  expect(generateDEK).not.toHaveBeenCalled();
}

beforeAll(async () => {
  await import("../../features/auth/EncryptedAccountPage");
});

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  sessionStorage.clear();
  FakeWebSocket.opened = [];
  Object.assign(server, {
    auth: "on", mode: "active", signedIn: false, totp: false, mfaRequired: false, state: "active", role: "user", hasDek: true, links: [], linksFail: false, sent: [],
  });
  setCsrfToken(null);
  setWorkspaceClosed(false);
  useUi.setState({ toasts: [] });
  useAuth.setState({
    status: null, user: null, encrypted: false, dek: null, gate: "loading", pendingRecoveryKey: null, pendingMfa: null,
    mfaEnrollmentPassword: null, error: null, cleanupError: null,
  });
  vi.stubGlobal("WebSocket", FakeWebSocket);
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    const sent: Sent = {
      line: `${init.method ?? "GET"} ${url}`,
      headers: (init.headers ?? {}) as Record<string, string>,
      body: init.body ? JSON.parse(String(init.body)) as Record<string, unknown> : undefined,
    };
    server.sent.push(sent);
    const { status, body } = answer(sent);
    return new Response(JSON.stringify(body), { status });
  });
});

afterEach(async () => {
  await flush();
  view?.unmount();
  view = undefined;
  await flush();
  unlockApp();
  vi.unstubAllGlobals();
});

describe("replay links from before the switch", () => {
  const link = (id: string, days: number, more = {}) => ({
    id, owner_id: "u-1", transcript_id: "t-1", label: "Secret host", size: 2048, created_at: Date.now() - 86_400_000, expires_at: Date.now() + days * 86_400_000, ...more,
  });
  const linkCard = () => document.querySelector<HTMLElement>("[data-testid=replay-links-card]")!;
  const shown = () => [...linkCard().querySelectorAll<HTMLElement>("[data-link-id]")].map((item) => item.dataset.linkId);

  it("lists the working ones by times alone and revokes one after a question", async () => {
    server.links = [link("l-2", 5), link("l-1", 2, { last_accessed_at: Date.now() }), link("l-3", 9, { revoked_at: 1 }), link("l-4", -1)];
    await openAccountPage();
    await flushUntil(() => shown().length > 0);
    expect(shown()).toEqual(["l-1", "l-2"]);
    expect(linkCard().textContent).not.toContain("Secret host");
    expect(linkCard().querySelector("a, input")).toBeNull();

    await press("Revoke link", linkCard());
    expect(sentTo("POST /share/transcripts/l-1/revoke")).toEqual([]);
    await flushUntil(() => document.querySelector("[role=alertdialog], [role=dialog]") !== null);
    await press("Revoke link", document.querySelector("[role=alertdialog], [role=dialog]")!);
    await flushUntil(() => shown().length === 1);
    expect(sentTo("POST /share/transcripts/l-1/revoke")).toHaveLength(1);
    expect(shown()).toEqual(["l-2"]);
  });

  it("says when there are none, and does not say so when the list could not be read", async () => {
    server.linksFail = true;
    await openAccountPage();
    await flushUntil(() => linkCard().querySelector("[role=alert]") !== null);
    expect(linkCard().textContent).not.toContain("No replay link");
    server.linksFail = false;
    await press("Retry", linkCard());
    await flushUntil(() => linkCard().textContent!.includes("No replay link of this account works any more."));
    expect(linkCard().querySelector("[role=alert]")).toBeNull();
  });
});

describe("signing in to an encrypted account", () => {
  it("opens the account page and asks for nothing but account data", async () => {
    openPage();
    await submitSignIn();
    await flushUntil(() => accountPage()?.textContent?.includes("laptop") === true);

    expect(sentTo("POST /auth/login")[0].headers["X-NexTerm-E2EE"]).toBe("1");
    expect([...new Set(sentLines())].sort()).toEqual([
      "GET /auth/devices", "GET /auth/me", "GET /auth/sessions", "GET /auth/status", "GET /auth/totp", "GET /share/transcripts", "POST /auth/login",
    ]);
    expectNoWorkspaceAccess();
    expectNoKey();
  });

  it("opens the account page after the second factor", async () => {
    server.totp = true;
    openPage();
    await submitSignIn();
    await flushUntil(() => document.querySelector("input[autocomplete=one-time-code]") !== null);
    setInputValue(input("input[autocomplete=one-time-code]"), "123456");
    await press("Verify and sign in");
    await flushUntil(() => accountPage() !== null);

    expect(sentTo("POST /auth/totp/login")[0].headers["X-NexTerm-E2EE"]).toBe("1");
    expect(useAuth.getState().pendingMfa).toBeNull();
    expectNoWorkspaceAccess();
    expectNoKey();
  });

  it("treats a mode it does not know as encrypted", async () => {
    server.mode = "something-newer";
    openPage();
    await submitSignIn();
    await flushUntil(() => accountPage() !== null);
    expectNoWorkspaceAccess();
    expectNoKey();
  });

  it("opens the account page for a live session, removing what an ordinary session left", async () => {
    sessionStorage.setItem(DEK_KEY, "old");
    sessionStorage.setItem("nexterm.sessionDek.v1.u-2", "old");
    localStorage.setItem("nexterm.connectHistory.v1", "{}");
    localStorage.setItem("nexterm:closed-tabs-v1:u-1", "{}");
    localStorage.setItem("nexterm.quickCommands.v1.account", "[]");
    localStorage.setItem("nexterm:closed-tabs-v1:u-2", "{}");
    localStorage.setItem("nexterm.theme.v1", "light");
    await openAccountPage();

    expect(Object.keys(localStorage).sort()).toEqual(["nexterm.theme.v1", "nexterm:closed-tabs-v1:u-2"]);
    expectNoWorkspaceAccess();
    expectNoKey();
  });

  it("opens the account page for a platform session", async () => {
    server.auth = "platform";
    openPage();
    await flushUntil(() => accountPage() !== null);
    expect(sentTo("POST /auth/platform-session")[0].headers["X-NexTerm-E2EE"]).toBe("1");
    expectNoWorkspaceAccess();
  });

  it("stays on the account page when a platform session ended", async () => {
    server.auth = "platform";
    openPage();
    await flushUntil(() => accountPage() !== null);
    server.signedIn = false;
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
    await flushUntil(() => sentTo("POST /auth/platform-session").length === 2);
    await flushUntil(() => accountPage() !== null);
    expect(useAuth.getState().user?.id).toBe("u-1");
    expectNoWorkspaceAccess();
  });

  it("asks for a new sign-in when the browser was locked", async () => {
    lockApp();
    server.signedIn = true;
    openPage();
    await flushUntil(() => useAuth.getState().gate === "login");
    expect(accountPage()).toBeNull();
    expect(sentLines()).toContain("POST /auth/logout");
    await submitSignIn();
    await flushUntil(() => accountPage() !== null);
    expect(isAppLocked()).toBe(false);
    expectNoWorkspaceAccess();
  });
});

describe("forced steps of an encrypted account", () => {
  it("sets the new password after an administrator's reset without a key", async () => {
    server.state = "reset_required";
    openPage();
    await submitSignIn();
    await flushUntil(() => document.querySelector("input[autocomplete=new-password]") !== null);
    setInputValue(input("input[autocomplete=current-password]"), "temp-123456");
    for (const field of document.querySelectorAll<HTMLInputElement>("input[autocomplete=new-password]")) setInputValue(field, "new-123456");
    await press("Set new password");
    await flushUntil(() => accountPage() !== null);

    expect(sentTo("POST /auth/password")[0].body).toEqual({ old_password: "temp-123456", new_password: "new-123456" });
    expectNoWorkspaceAccess();
    expectNoKey();
  });

  it("leads through the required two-factor enrolment to the account page", async () => {
    server.mfaRequired = true;
    openPage();
    await submitSignIn();
    await flushUntil(() => document.querySelector("input[autocomplete=one-time-code]") !== null);
    expect(useAuth.getState().mfaEnrollmentPassword).toBeNull();
    setInputValue(input("input[autocomplete=one-time-code]"), "123456");
    await press("Confirm binding");
    await flushUntil(() => document.body.textContent?.includes("code-1") === true);
    // The recovery codes stay until they are saved, whatever the tab does meanwhile.
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
    await flush();
    expect(document.body.textContent).toContain("code-1");
    await press("Copy all");
    await press("Continue");
    await flushUntil(() => accountPage() !== null);
    expectNoWorkspaceAccess();
    expectNoKey();
  });
});

describe("the account page", () => {
  it("explains the encryption and links to the app", async () => {
    await openAccountPage();
    const encryption = document.querySelector<HTMLElement>("[data-testid=encryption-card]")!;
    expect(encryption.textContent).toContain("used in the NexTerm app");
    expect(encryption.querySelector("a")?.getAttribute("href")).toBe("https://github.com/Hello-CTF/NexTerm/releases");
    expect(accountPage()!.textContent).toContain("alice");
    expect(accountPage()!.textContent).toContain("Regular user");
    expect(document.body.textContent).not.toContain("User management");
  });

  it("changes the password without key envelopes", async () => {
    await openAccountPage();
    await press("Change password", card("Change password"));
    setInputValue(input('input[aria-label="Current password"]'), "pw-123456");
    setInputValue(input('input[aria-label="New password"]'), "new-123456");
    setInputValue(input('input[aria-label="Confirm new password"]'), "new-123456");
    await press("Confirm change");
    await flushUntil(() => useUi.getState().toasts.length > 0);

    expect(sentTo("POST /auth/password")[0].body).toEqual({ old_password: "pw-123456", new_password: "new-123456" });
    expect(useUi.getState().toasts.map((toast) => toast.text)).toEqual(["Password changed; sessions on other devices have been signed out"]);
    expect(document.body.textContent).toContain("Password changed");
    expectNoWorkspaceAccess();
    expectNoKey();
  });

  it("says that revoking a device does not change the key before it revokes one", async () => {
    await openAccountPage();
    await press("Revoke", card("Registered devices"));
    const dialog = document.querySelector<HTMLElement>("[role=dialog], [role=alertdialog]")!;
    expect(dialog.textContent).toContain("The encryption key stays the same");
    expect(sentLines()).not.toContain("DELETE /auth/devices/d-1");
    act(() => [...dialog.querySelectorAll("button")].at(-1)!.click());
    await flushUntil(() => sentLines().includes("DELETE /auth/devices/d-1"));
    expect(sentTo("DELETE /auth/devices/d-1")[0].headers["X-NexTerm-CSRF"]).toBe(`csrf-${server.session}`);
  });

  it("turns on two-factor authentication", async () => {
    await openAccountPage();
    await press("Turn on two-factor authentication");
    await flushUntil(() => document.querySelector('input[aria-label="Verification code"]') !== null);
    setInputValue(input('input[aria-label="Verification code"]'), "123456");
    await press("Confirm binding");
    await flushUntil(() => document.body.textContent?.includes("code-1") === true);
    expectNoWorkspaceAccess();
  });

  it.each([
    ["Sign out", "Account", "POST /auth/logout"],
    ["Sign out of all sessions", "Sign-in sessions", "POST /auth/logout-all"],
  ])("%s returns to the sign-in form", async (label, title, request) => {
    await openAccountPage();
    await press(label, card(title));
    const dialog = document.querySelector<HTMLElement>("[role=dialog], [role=alertdialog]")!;
    act(() => [...dialog.querySelectorAll("button")].at(-1)!.click());
    await flushUntil(() => document.querySelector("input[autocomplete=username]") !== null);
    expect(sentLines()).toContain(request);
    expect(accountPage()).toBeNull();
    expect(useAuth.getState().encrypted).toBe(false);
    expectNoWorkspaceAccess();
  });

  it("offers administration to a super administrator", async () => {
    server.role = "superadmin";
    await openAccountPage();
    await flushUntil(() => sentLines().includes("GET /admin/mcp/tokens") && document.body.textContent?.includes("Open registration") === true);
    expect(card("User management").textContent).toContain("alice");
    expectNoWorkspaceAccess();
  });

  it("refuses to verify a password against a key this account does not have", async () => {
    await openAccountPage();
    server.sent = [];
    await expect(useAuth.getState().verifyPassword("pw-123456")).rejects.toThrow();
    await expect(act(() => useAuth.getState().unlockDEK("pw-123456"))).rejects.toThrow();
    expect(server.sent).toEqual([]);
  });
});

describe("a mode change while the page is open", () => {
  it("leaves the workspace when a call is refused because the account became encrypted", async () => {
    server.mode = "";
    await openWorkspace();
    expect(useAuth.getState().dek).not.toBeNull();
    server.mode = "active";
    await act(async () => {
      await expect(call("asset_list")).rejects.toMatchObject({ code: "forbidden" });
    });
    await flushUntil(() => reloadPage.mock.calls.length > 0);

    expect(sentLines()).toEqual(["POST /rpc", "GET /auth/me"]);
    expect(reloadPage).toHaveBeenCalledTimes(1);
    expect(workspaceShown()).toBe(false);
    expectNoKey();
    // Nothing the old workspace still tries leaves this tab.
    await expect(call("group_list")).rejects.toMatchObject({ code: "forbidden", message: CLOSED });
    subscribeEvent("sync://status", () => {});
    expect(sentTo("POST /rpc")).toHaveLength(1);
    expect(FakeWebSocket.opened).toEqual([]);
  });

  it("does not store a key when the account became encrypted during an unlock", async () => {
    server.mode = "";
    await openWorkspace();
    act(() => useAuth.getState().lockDEK());
    sessionStorage.clear();
    server.mode = "active";
    await act(async () => {
      await expect(useAuth.getState().unlockDEK("pw-123456")).rejects.toMatchObject({ code: "forbidden" });
    });
    await flushUntil(() => reloadPage.mock.calls.length > 0);
    expectNoKey();
  });

  it("goes to sign-in when the switch revoked the session, then opens the account page through a reload", async () => {
    server.mode = "";
    await openWorkspace();
    server.mode = "active";
    server.signedIn = false;
    await act(async () => {
      await call("asset_list").catch(() => undefined);
    });
    await flushUntil(() => useAuth.getState().gate === "login");
    expect(sessionStorage.getItem(DEK_KEY)).toBeNull();
    await submitSignIn();
    await flushUntil(() => reloadPage.mock.calls.length > 0);
    expect(sentLines()).not.toContain("GET /auth/dek");
    expect(workspaceShown()).toBe(false);
    expectNoKey();
  });

  it("leaves the workspace when the switch revoked a platform session", async () => {
    server.mode = "";
    server.auth = "platform";
    await openWorkspace();
    server.mode = "active";
    server.signedIn = false;
    await act(async () => {
      await call("asset_list").catch(() => undefined);
    });
    await flushUntil(() => reloadPage.mock.calls.length > 0);
    expect(sentLines()).toEqual(["POST /rpc", "GET /auth/status", "GET /auth/me", "POST /auth/platform-session"]);
    expect(workspaceShown()).toBe(false);
    expectNoKey();
  });

  it("checks a workspace restored from the back/forward cache", async () => {
    server.mode = "";
    await openWorkspace();
    server.mode = "active";
    act(() => void window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: false })));
    await flush();
    expect(server.sent).toEqual([]);
    act(() => void window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })));
    await flushUntil(() => reloadPage.mock.calls.length > 0);
    expect(sentLines()).toEqual(["GET /auth/me"]);
    expectNoKey();
  });

  it("follows a sign-out in another tab when the account page is shown again", async () => {
    await openAccountPage();
    server.signedIn = false;
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
    await flushUntil(() => document.querySelector("input[autocomplete=username]") !== null);
    expect(accountPage()).toBeNull();
    expectNoWorkspaceAccess();
  });

  it("opens the workspace after encryption was turned off and the user signed in again", async () => {
    await openAccountPage();
    server.mode = "";
    server.signedIn = false;
    act(() => void window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })));
    await submitSignIn();
    await flushUntil(workspaceShown);
    expect(startWorkspace).toHaveBeenCalledTimes(1);
    expect(reloadPage).not.toHaveBeenCalled();
    expect(useAuth.getState().dek).not.toBeNull();
    expect(sessionStorage.getItem(DEK_KEY)).not.toBeNull();
    await act(async () => {
      await expect(call("asset_list")).resolves.toEqual([]);
    });
  });
});

describe("an ordinary account", () => {
  beforeEach(() => {
    server.mode = "";
  });

  it("signs in with the same requests as before plus the support header", async () => {
    openPage();
    await submitSignIn();
    await flushUntil(workspaceShown);
    expect(sentLines()).toEqual(["GET /auth/status", "GET /auth/me", "POST /auth/login", "GET /auth/dek", "GET /auth/preferences"]);
    expect(sentTo("POST /auth/login")[0].headers).toEqual({
      accept: "application/json", "content-type": "application/json", "X-NexTerm-Client": "browser", "X-NexTerm-E2EE": "1",
    });
    expect(sentTo("POST /auth/login")[0].body).toEqual({ username: "alice", password: "pw-123456" });
    expect(startWorkspace).toHaveBeenCalledTimes(1);
    expect(accountPage()).toBeNull();
  });

  it("still creates a data key for an account that has none", async () => {
    server.hasDek = false;
    openPage();
    await submitSignIn();
    await flushUntil(() => sentLines().includes("POST /auth/dek"));
    expect(generateDEK).toHaveBeenCalledTimes(1);
  });

  it("still sends new envelopes after an administrator's reset", async () => {
    server.state = "reset_required";
    openPage();
    await submitSignIn();
    await flushUntil(() => document.querySelector("input[autocomplete=new-password]") !== null);
    setInputValue(input("input[autocomplete=current-password]"), "temp-123456");
    for (const field of document.querySelectorAll<HTMLInputElement>("input[autocomplete=new-password]")) setInputValue(field, "new-123456");
    await press("Set new password");
    await flushUntil(workspaceShown);
    expect(Object.keys(sentTo("POST /auth/password")[0].body!).sort()).toEqual([
      "dek_envelope", "kdf_params", "kdf_salt", "new_password", "old_password", "recovery_envelope", "recovery_hash",
    ]);
    expect(useAuth.getState().pendingRecoveryKey).not.toBeNull();
  });

  it("points a forgotten password of an encrypted account to the app", async () => {
    server.mode = "active";
    openPage();
    await flushUntil(() => document.querySelector("input[autocomplete=username]") !== null);
    await press("Reset password with recovery key");
    setInputValue(input("input[autocomplete=username]"), "alice");
    setInputValue(input("input[data-no-dictation]"), "AAAA-BBBB");
    for (const field of document.querySelectorAll<HTMLInputElement>("input[autocomplete=new-password]")) setInputValue(field, "new-123456");
    await press("Reset password and sign in");
    await flushUntil(() => document.querySelector("[role=alert]") !== null);
    expect(document.querySelector("[role=alert]")!.textContent).toContain("in the NexTerm app with the account key");
    expect(sentLines()).not.toContain("POST /auth/login");
  });
});
