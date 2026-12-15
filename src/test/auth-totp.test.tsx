/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { flush, flushUntil as flushUntilBase, mount, setInputValue, clickButton, type MountedView } from "./features/reactTestUtils";

async function flushUntil(predicate: () => boolean, maxTicks = 60): Promise<void> {
  await flush();
  await flushUntilBase(predicate, maxTicks);
  await flush();
}

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    status: vi.fn(),
    me: vi.fn(),
    login: vi.fn(),
    totpLogin: vi.fn(),
    logout: vi.fn(),
    dekGet: vi.fn(),
    dekUpload: vi.fn(),
  };
});

vi.mock("../ipc/authApi", async (importOriginal) => {
  const original = await importOriginal<typeof import("../ipc/authApi")>();
  return {
    ...original,
    authApi: {
      status: mocks.status,
      me: mocks.me,
      login: mocks.login,
      totpLogin: mocks.totpLogin,
      logout: mocks.logout,
      dekGet: mocks.dekGet,
      dekUpload: mocks.dekUpload,
    },
  };
});

// Avoid real argon2id (production params take seconds per run): stub all envelope generation/unwrapping, keep the rest real.
vi.mock("../features/auth/crypto", async (importOriginal) => {
  const original = await importOriginal<typeof import("../features/auth/crypto")>();
  return {
    ...original,
    generateDEK: vi.fn(() => new Uint8Array(32).fill(9)),
    wrapDEKWithPassword: vi.fn().mockResolvedValue({
      envelope: new Uint8Array(60).fill(1),
      salt: new Uint8Array(16).fill(2),
      params: '{"t":3,"m":65536,"p":4}',
    }),
    wrapDEKWithRecovery: vi.fn().mockResolvedValue(new Uint8Array(60).fill(3)),
    recoveryKeyHash: vi.fn().mockResolvedValue("hash-1"),
    unwrapDEKWithPassword: vi.fn().mockResolvedValue(new Uint8Array(32).fill(9)),
  };
});

import { AuthGate } from "../features/auth/AuthGate";
import { useAuth } from "../features/auth/store";
import { getCsrfToken } from "../ipc/authApi";

const ADMIN = {
  id: "u-admin",
  username: "root",
  display_name: "",
  role: "superadmin" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: true,
  created_at: 1,
  updated_at: 1,
  last_login_at: 1,
};

let mounted: MountedView | undefined;

function resetStore() {
  useAuth.setState({
    status: null,
    user: null,
    dek: null,
    gate: "loading",
    pendingRecoveryKey: null,
    pendingMfa: null,
    mfaEnrollmentPassword: null,
    error: null,
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  resetStore();
  mocks.status.mockResolvedValue({ initialized: true, registration_open: false, auth: "on" });
  mocks.me.mockRejectedValue({ code: "forbidden", message: "会话无效或缺失", status: 401 });
  mocks.login.mockResolvedValue({ mfa_required: true, ticket: "ticket-1", expires_at: 1 });
  mocks.totpLogin.mockResolvedValue({ user: ADMIN, csrf_token: "csrf-mfa" });
  mocks.logout.mockResolvedValue({ ok: true });
  mocks.dekGet.mockResolvedValue({
    dek_envelope: "",
    kdf_salt: "",
    kdf_params: '{"t":3,"m":65536,"p":4}',
    recovery_envelope: "",
    recovery_hash: "",
  });
  mocks.dekUpload.mockResolvedValue({ ok: true });
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  await flush();
  resetStore();
});

describe("second step of TOTP login (store)", () => {
  it("holds an MFA challenge ticket after password verification instead of creating a session", async () => {
    useAuth.setState({ gate: "login" });
    await useAuth.getState().login("root", "pw-123456");
    const state = useAuth.getState();
    expect(state.pendingMfa).toMatchObject({ ticket: "ticket-1", username: "root", password: "pw-123456" });
    expect(state.user).toBeNull();
    expect(state.dek).toBeNull();
    expect(state.gate).toBe("login");
    expect(getCsrfToken()).toBeNull();
  });

  it("completes login after verifyMfa by recording CSRF, unwrapping the DEK, and entering the app", async () => {
    await useAuth.getState().login("root", "pw-123456");
    await useAuth.getState().verifyMfa("123456");
    const state = useAuth.getState();
    expect(mocks.totpLogin).toHaveBeenCalledWith("ticket-1", "123456");
    expect(state.pendingMfa).toBeNull();
    expect(state.user?.username).toBe("root");
    expect(state.dek).not.toBeNull();
    expect(state.gate).toBe("ready");
    expect(getCsrfToken()).toBe("csrf-mfa");
  });

  it("keeps the ticket and error after verifyMfa fails and clears them in cancelMfa", async () => {
    mocks.totpLogin.mockRejectedValue({ code: "forbidden", message: "Incorrect verification code" });
    await useAuth.getState().login("root", "pw-123456");
    await expect(useAuth.getState().verifyMfa("000000")).rejects.toMatchObject({ code: "forbidden" });
    expect(useAuth.getState().pendingMfa?.ticket).toBe("ticket-1");
    expect(useAuth.getState().error?.message).toBe("Incorrect verification code");

    useAuth.getState().cancelMfa();
    expect(useAuth.getState().pendingMfa).toBeNull();
    expect(useAuth.getState().error).toBeNull();
  });
});

describe("AuthGate TOTP challenge form", () => {
  it("renders the two-factor form for pendingMfa and submits through verifyMfa", async () => {
    useAuth.setState({ gate: "login", pendingMfa: { ticket: "ticket-1", username: "root", password: "pw" } });
    mounted = mount(createElement(AuthGate));
    await flush();
    await flushUntil(() => mounted!.container.textContent?.includes("Two-factor authentication"));

    const input = mounted.container.querySelector("input")!;
    setInputValue(input, "123456");
    clickButton(mounted.container, "Verify and sign in");
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(mocks.totpLogin).toHaveBeenCalledWith("ticket-1", "123456");
    expect(useAuth.getState().pendingMfa).toBeNull();
  });

  it("cancels the MFA challenge with the back button and returns to password login", async () => {
    useAuth.setState({ gate: "login", pendingMfa: { ticket: "ticket-1", username: "root", password: "pw" } });
    mounted = mount(createElement(AuthGate));
    await flush();
    await flushUntil(() => mounted!.container.textContent?.includes("Two-factor authentication"));

    clickButton(mounted.container, "Back to sign-in");
    await flush();
    expect(useAuth.getState().pendingMfa).toBeNull();
    await flushUntil(() => mounted!.container.querySelectorAll("input").length >= 2);
  });
});
