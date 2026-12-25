/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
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
    init: vi.fn(),
    login: vi.fn(),
    logout: vi.fn(),
    dekGet: vi.fn(),
    dekUpload: vi.fn(),
    changePassword: vi.fn(),
    recoveryReset: vi.fn(),
    writeText: vi.fn(),
  };
});

vi.mock("../ipc/authApi", async (importOriginal) => {
  const original = await importOriginal<typeof import("../ipc/authApi")>();
  return {
    ...original,
    authApi: {
      status: mocks.status,
      me: mocks.me,
      init: mocks.init,
      login: mocks.login,
      register: mocks.login,
      logout: mocks.logout,
      dekGet: mocks.dekGet,
      dekUpload: mocks.dekUpload,
      changePassword: mocks.changePassword,
      recoveryReset: mocks.recoveryReset,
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
import { AuthApiError } from "../ipc/authApi";

const ADMIN = {
  id: "u-admin",
  username: "root",
  display_name: "",
  role: "superadmin" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: false,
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
    droppedKeyNotice: null,
    error: null,
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  resetStore();
  mocks.writeText.mockResolvedValue(undefined);
  Object.assign(navigator, { clipboard: { writeText: mocks.writeText } });
  mocks.status.mockResolvedValue({ initialized: true, registration_open: false, auth: "on" });
  mocks.me.mockRejectedValue({ code: "forbidden", message: "The session is invalid or missing; sign in again", status: 401 });
  mocks.init.mockResolvedValue({ user: ADMIN, csrf_token: "csrf-1" });
  mocks.login.mockResolvedValue({ user: ADMIN, csrf_token: "csrf-1" });
  mocks.logout.mockResolvedValue({ ok: true });
  mocks.dekGet.mockResolvedValue({
    dek_envelope: "",
    kdf_salt: "",
    kdf_params: '{"t":3,"m":65536,"p":4}',
    recovery_envelope: "",
    recovery_hash: "",
  });
  mocks.dekUpload.mockResolvedValue({ ok: true });
  mocks.changePassword.mockResolvedValue({ ok: true });
  mocks.recoveryReset.mockResolvedValue({ ok: true });
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  await flush();
  resetStore();
});

function mountGate(): MountedView {
  return mount(createElement(AuthGate));
}

describe("AuthGate initial setup", () => {
  it("shows the setup form when uninitialized and displays the recovery key after submitting the initialization code, account, and password", async () => {
    mocks.status.mockResolvedValue({ initialized: false, registration_open: false, auth: "on" });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Initialize NexTerm"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "console-init-code");
    setInputValue(inputs[1], "root");
    setInputValue(inputs[2], "pw-123456");
    setInputValue(inputs[3], "pw-123456");
    await flush();
    clickButton(mounted.container, "Create super administrator");

    await flushUntil(() => mocks.init.mock.calls.length > 0);
    expect(mocks.init).toHaveBeenCalledWith(
      expect.objectContaining({
        code: "console-init-code",
        username: "root",
        password: "pw-123456",
        dekEnvelope: expect.any(Uint8Array),
        recoveryEnvelope: expect.any(Uint8Array),
        recoveryHash: "hash-1",
      }),
    );

    // Recovery key is shown only once; entry is allowed after copying
    await flushUntil(() => mounted!.container.textContent?.includes("Recovery key (shown only once)"));
    const copyBtn = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Copy"));
    expect(copyBtn).toBeTruthy();
    expect(mounted.container.textContent).toContain("Saved, enter the app");
  });

  it("does not submit when the two passwords differ", async () => {
    mocks.status.mockResolvedValue({ initialized: false, registration_open: false, auth: "on" });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Initialize NexTerm"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "console-init-code");
    setInputValue(inputs[1], "root");
    setInputValue(inputs[2], "pw-123456");
    setInputValue(inputs[3], "pw-different");
    await flush();
    clickButton(mounted.container, "Create super administrator");
    await flush();
    expect(mocks.init).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("The two passwords do not match");
  });
});

describe("AuthGate loopback login bypass", () => {
  it("enters the app directly for an uninitialized loopback instance without showing the setup gate", async () => {
    mocks.status.mockResolvedValue({ initialized: false, registration_open: false, auth: "loopback" });
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(useAuth.getState().gate).toBe("ready");
    expect(mounted.container.querySelector(".fixed.inset-0")).toBeNull();
    expect(mounted.container.textContent ?? "").not.toContain("Initialize NexTerm");
    expect(mocks.me).not.toHaveBeenCalled();
  });

  it("becomes anonymously ready for an initialized signed-out loopback instance without showing the login gate", async () => {
    mocks.status.mockResolvedValue({ initialized: true, registration_open: false, auth: "loopback" });
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(useAuth.getState().gate).toBe("ready");
    expect(mounted.container.querySelector(".fixed.inset-0")).toBeNull();
  });

  it("opens setup from settings for an uninitialized loopback instance and returns to anonymous use", async () => {
    mocks.status.mockResolvedValue({ initialized: false, registration_open: false, auth: "loopback" });
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");

    // "Initialize account" entry on the settings page account card
    act(() => useAuth.setState({ gate: "setup" }));
    await flushUntil(() => mounted!.container.textContent?.includes("Initialize NexTerm"));
    clickButton(mounted.container, "Skip setup and use anonymously");
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(mounted.container.querySelector(".fixed.inset-0")).toBeNull();
  });

  it("offers no anonymous exit from the setup gate for an uninitialized auth=on instance", async () => {
    mocks.status.mockResolvedValue({ initialized: false, registration_open: false, auth: "on" });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Initialize NexTerm"));
    const skip = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Skip setup"));
    expect(skip).toBeUndefined();
  });

  it("sets status.initialized to true after successful loopback initialization", async () => {
    mocks.status.mockResolvedValue({ initialized: false, registration_open: false, auth: "loopback" });
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");

    act(() => useAuth.setState({ gate: "setup" }));
    await flushUntil(() => mounted!.container.textContent?.includes("Initialize NexTerm"));
    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "console-init-code");
    setInputValue(inputs[1], "root");
    setInputValue(inputs[2], "pw-123456");
    setInputValue(inputs[3], "pw-123456");
    await flush();
    clickButton(mounted.container, "Create super administrator");

    await flushUntil(() => mocks.init.mock.calls.length > 0);
    await flushUntil(() => useAuth.getState().status?.initialized === true);
    expect(useAuth.getState().gate).toBe("ready");
    await flushUntil(() => mounted!.container.textContent?.includes("Recovery key (shown only once)"));
  });
});

describe("AuthGate auth=off", () => {
  it("normalizes an auth=off 403 during refresh to anonymous ready with no gate or error", async () => {
    mocks.status.mockRejectedValue(new AuthApiError("accounts_off", "Shared workspace mode is active (account sign-in is not enabled), so account features are unavailable", 403));
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(useAuth.getState().status?.auth).toBe("off");
    expect(useAuth.getState().error).toBeNull();
    expect(mounted.container.querySelector(".fixed.inset-0")).toBeNull();
    expect(mocks.me).not.toHaveBeenCalled();
  });

  it("recognizes the auth=off 403 of an older server by its message", async () => {
    mocks.status.mockRejectedValue(new AuthApiError("forbidden", "当前为共享工作区模式（未启用账号登录），账号功能不可用", 403));
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(useAuth.getState().status?.auth).toBe("off");
    expect(useAuth.getState().error).toBeNull();
  });

  it("does not normalize other 403 errors to auth=off and preserves the error as-is", async () => {
    mocks.status.mockRejectedValue(new AuthApiError("forbidden", "Incorrect username or password", 403));
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(useAuth.getState().status).toBeNull();
    expect(useAuth.getState().error?.message).toBe("Incorrect username or password");
  });

  it("offers an exit back to the app when setup is opened while auth=off", async () => {
    mocks.status.mockResolvedValue({ initialized: false, registration_open: false, auth: "off" });
    mounted = mountGate();
    await flushUntil(() => useAuth.getState().gate === "ready");

    act(() => useAuth.setState({ gate: "setup" }));
    await flushUntil(() => mounted!.container.textContent?.includes("Initialize NexTerm"));
    clickButton(mounted.container, "Accounts are turned off. Back to the app.");
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(mounted.container.querySelector(".fixed.inset-0")).toBeNull();
  });
});

describe("AuthGate fullscreen recovery-key gate", () => {
  it("keeps recovery in the same fullscreen gate and blocks entry until the key is copied", async () => {
    useAuth.setState({
      status: { initialized: true, registration_open: false, auth: "on" },
      user: { id: "u-admin", username: "root", display_name: "", role: "superadmin", state: "active", must_change_password: false, mfa_enabled: false, created_at: 1, updated_at: 1, last_login_at: 1 },
      dek: new Uint8Array(32).fill(9),
      gate: "ready",
      pendingRecoveryKey: { canonical: "X3QSWQP4PY4PVVAYPH7RNDV2CUAIQUKU", formatted: "X3QS-WQP4-PY4P-VVAY-PH7R-NDV2-CUAI-QUKU" },
      error: null,
    });
    mounted = mountGate();
    await flush();
    await flushUntil(() => mounted!.container.textContent?.includes("Recovery key (shown only once)"));

    // Fullscreen gate container (fixed inset-0) is present, the underlying app is covered
    const gate = mounted.container.querySelector(".fixed.inset-0");
    expect(gate).not.toBeNull();

    // "Saved manually" is unavailable before copying
    const doneBtn = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Saved, enter the app")) as HTMLButtonElement | undefined;
    expect(doneBtn?.disabled).toBe(true);

    // Available after copying
    const copyBtn = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Copy")) as HTMLButtonElement | undefined;
    act(() => copyBtn?.click());
    await flush();
    const doneBtn2 = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Saved, enter the app")) as HTMLButtonElement | undefined;
    expect(doneBtn2?.disabled).toBe(false);
  });

  it("shows the notice about a dropped key once, then the gate behind it", async () => {
    useAuth.setState({ gate: "login", droppedKeyNotice: "The password of root is saved" });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.querySelector("[role=alert]")?.textContent === "The password of root is saved");
    clickButton(mounted.container, "OK");
    await flushUntil(() => mounted!.container.querySelector("input[autocomplete=username]") !== null);
    expect(mounted.container.textContent).not.toContain("The password of root is saved");
  });

  it("shows a manual-copy path when recovery-key copying fails and still allows entry after confirmation", async () => {
    const formatted = "X3QS-WQP4-PY4P-VVAY-PH7R-NDV2-CUAI-QUKU";
    mocks.writeText.mockRejectedValue(new Error("denied"));
    useAuth.setState({
      status: { initialized: true, registration_open: false, auth: "on" },
      user: ADMIN,
      dek: new Uint8Array(32).fill(9),
      gate: "ready",
      pendingRecoveryKey: { canonical: "X3QSWQP4PY4PVVAYPH7RNDV2CUAIQUKU", formatted },
      error: null,
    });
    mounted = mountGate();
    await flush();
    await flushUntil(() => mounted!.container.textContent?.includes("Recovery key (shown only once)"));

    clickButton(mounted.container, "Copy");
    await flushUntil(() => mounted!.container.textContent?.includes("Copy failed. Copy the recovery key manually."));
    const doneBtn = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Saved, enter the app")) as HTMLButtonElement;
    const copyBtn = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Copy") as HTMLButtonElement;
    expect(mocks.writeText).toHaveBeenCalledWith(formatted);
    expect(doneBtn.disabled).toBe(false);
    expect(copyBtn.textContent).not.toContain("Copied");
    expect(mounted.container.textContent).toContain(formatted);
  });
});

describe("AuthGate login", () => {
  it("shows the login form for an initialized signed-out instance and enters the app after login", async () => {
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "root");
    setInputValue(inputs[1], "pw-123456");
    await flush();
    clickButton(mounted.container, "Sign in");

    await flushUntil(() => mocks.login.mock.calls.length > 0);
    expect(mocks.login).toHaveBeenCalledWith("root", "pw-123456", undefined);
    await flushUntil(() => useAuth.getState().user?.id === "u-admin");
    await flushUntil(() => useAuth.getState().gate === "ready");
    expect(useAuth.getState().gate).toBe("ready");
  });

  it("shows only the in-progress login state while login is pending", async () => {
    let resolveLogin!: (value: { user: typeof ADMIN; csrf_token: string }) => void;
    mocks.login.mockImplementation(
      () => new Promise<{ user: typeof ADMIN; csrf_token: string }>((resolve) => { resolveLogin = resolve; }),
    );
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "root");
    setInputValue(inputs[1], "pw-123456");
    await flush();
    clickButton(mounted.container, "Sign in");

    await flushUntil(() => mounted!.container.textContent?.includes("Signing in…"));
    expect(mounted.container.textContent).not.toContain("Unlock");
    expect(mounted.container.textContent).not.toMatch(/decrypt/i);
    resolveLogin({ user: ADMIN, csrf_token: "csrf-1" });
    await flushUntil(() => useAuth.getState().gate === "ready");
  });

  it("generates and uploads an envelope locally for an admin-created user's first login, then shows the recovery key", async () => {
    // GET /auth/dek returns not_found (users created by an admin have no DEK envelope yet)
    mocks.dekGet.mockRejectedValue({ code: "not_found", message: "Not found: DEK envelope", status: 404 });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "alice");
    setInputValue(inputs[1], "pw-123456");
    await flush();
    clickButton(mounted.container, "Sign in");

    await flushUntil(() => mocks.dekUpload.mock.calls.length > 0);
    expect(mocks.dekUpload).toHaveBeenCalledWith(
      expect.objectContaining({
        dekEnvelope: expect.any(Uint8Array),
        recoveryEnvelope: expect.any(Uint8Array),
        recoveryHash: "hash-1",
      }),
    );
    // After a successful upload, enter the one-time recovery key display
    await flushUntil(() => mounted!.container.textContent?.includes("Recovery key (shown only once)"));
    expect(useAuth.getState().gate).toBe("ready");
  });

  it("shows the server error when login fails", async () => {
    mocks.login.mockRejectedValue({ code: "forbidden", message: "Incorrect username or password", status: 403 });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "root");
    setInputValue(inputs[1], "wrong-pw");
    await flush();
    clickButton(mounted.container, "Sign in");
    await flushUntil(() => mounted!.container.textContent?.includes("Incorrect username or password"));
    expect(useAuth.getState().user).toBeNull();
  });

  it("hides registration while closed and shows a working registration entry while open", async () => {
    mocks.status.mockResolvedValue({ initialized: true, registration_open: true, auth: "on" });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));
    expect(mounted.container.textContent).toContain("Register a new account");

    clickButton(mounted.container, "Register a new account");
    await flushUntil(() => mounted!.container.textContent?.includes("Register"));
    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "alice");
    setInputValue(inputs[2], "pw-123456");
    setInputValue(inputs[3], "pw-123456");
    await flush();
    clickButton(mounted.container, "Register and sign in");
    await flushUntil(() => useAuth.getState().user?.id === "u-admin");
    expect(mocks.init).not.toHaveBeenCalled();
  });
});

describe("AuthGate reset_required forced password change", () => {
  it("forces a new password before allowing a reset_required session", async () => {
    mocks.login.mockResolvedValue({
      user: { ...ADMIN, state: "reset_required", must_change_password: true },
      csrf_token: "csrf-1",
    });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "root");
    setInputValue(inputs[1], "temp-pw-123");
    await flush();
    clickButton(mounted.container, "Sign in");

    await flushUntil(() => mounted!.container.textContent?.includes("You must set a new password first"));
    const resetText = mounted.container.textContent ?? "";
    expect(resetText).toContain("The current temporary password is for this verification only.");
    expect(resetText).toContain("The data key, sessions and two-factor authentication have been cleared");
    expect(resetText).toContain("sync again from a device that still holds the data");
    expect(resetText).not.toMatch(/encrypted data (?:has|have) been cleared/i);
    const resetInputs = mounted.container.querySelectorAll("input");
    setInputValue(resetInputs[0], "temp-pw-123");
    setInputValue(resetInputs[1], "new-pw-123");
    setInputValue(resetInputs[2], "new-pw-123");
    await flush();
    clickButton(mounted.container, "Set new password");

    await flushUntil(() => mocks.changePassword.mock.calls.length > 0);
    // changePassword upserts the envelope in a transaction and verifies the temp password; dekUpload no longer runs first (insert-only would 409 forever on retry)
    expect(mocks.dekUpload).not.toHaveBeenCalled();
    expect(mocks.changePassword).toHaveBeenCalledWith(
      expect.objectContaining({ oldPassword: "temp-pw-123", newPassword: "new-pw-123" }),
    );
  });

  it("succeeds after retrying with the correct temporary password instead of getting stuck on an existing-envelope 409", async () => {
    mocks.login.mockResolvedValue({
      user: { ...ADMIN, state: "reset_required", must_change_password: true },
      csrf_token: "csrf-1",
    });
    mocks.changePassword.mockRejectedValueOnce({ code: "forbidden", message: "Incorrect current password", status: 403 });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "root");
    setInputValue(inputs[1], "temp-pw-123");
    await flush();
    clickButton(mounted.container, "Sign in");

    await flushUntil(() => mounted!.container.textContent?.includes("You must set a new password first"));
    const resetInputs = mounted.container.querySelectorAll("input");
    setInputValue(resetInputs[0], "wrong-temp-pw");
    setInputValue(resetInputs[1], "new-pw-123");
    setInputValue(resetInputs[2], "new-pw-123");
    await flush();
    clickButton(mounted.container, "Set new password");
    await flushUntil(() => mounted!.container.textContent?.includes("Incorrect current password"));

    // Retry: the correct temp password should reach changePassword (not 409 at dekUpload first)
    const retryInputs = mounted.container.querySelectorAll("input");
    setInputValue(retryInputs[0], "temp-pw-123");
    await flush();
    clickButton(mounted.container, "Set new password");
    await flushUntil(() => mocks.changePassword.mock.calls.length >= 2);
    expect(mocks.changePassword).toHaveBeenLastCalledWith(
      expect.objectContaining({ oldPassword: "temp-pw-123", newPassword: "new-pw-123" }),
    );
    expect(mocks.dekUpload).not.toHaveBeenCalled();
  });
});

describe("AuthGate recovery-key reset", () => {
  it("resets a forgotten password with the recovery key and logs in again", async () => {
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));

    clickButton(mounted.container, "Reset password with recovery key");
    await flushUntil(() => mounted!.container.textContent?.includes("Reset with recovery key"));
    expect(mounted.container.textContent).toContain("Two-factor authentication stays on.");

    const inputs = mounted.container.querySelectorAll("input");
    setInputValue(inputs[0], "root");
    setInputValue(inputs[1], "X3QSWQP4PY4PVVAYPH7RNDV2CUAIQUKU");
    setInputValue(inputs[2], "new-pw-123");
    setInputValue(inputs[3], "new-pw-123");
    await flush();
    clickButton(mounted.container, "Reset password and sign in");

    await flushUntil(() => mocks.recoveryReset.mock.calls.length > 0);
    expect(mocks.recoveryReset).toHaveBeenCalledWith(
      expect.objectContaining({
        username: "root",
        recoveryKey: "X3QSWQP4PY4PVVAYPH7RNDV2CUAIQUKU",
        newPassword: "new-pw-123",
      }),
    );
    await flushUntil(() => mocks.login.mock.calls.length > 0);
    expect(mocks.login).toHaveBeenCalledWith("root", "new-pw-123", undefined);
  });

  it("asks for the second factor after the reset, and goes to the sign-in form when that is cancelled", async () => {
    mocks.login.mockResolvedValue({ mfa_required: true, ticket: "t" });
    mounted = mountGate();
    await flushUntil(() => mounted!.container.textContent?.includes("Sign in"));
    clickButton(mounted.container, "Reset password with recovery key");
    await flushUntil(() => mounted!.container.textContent?.includes("Reset with recovery key"));
    const inputs = mounted.container.querySelectorAll("input");
    ["root", "X3QSWQP4PY4PVVAYPH7RNDV2CUAIQUKU", "new-pw-123", "new-pw-123"].forEach((value, i) => setInputValue(inputs[i], value));
    await flush();
    clickButton(mounted.container, "Reset password and sign in");
    await flushUntil(() => mounted!.container.textContent?.includes("Two-factor authentication"));
    expect(useAuth.getState().pendingMfa?.recovery).toBeDefined();

    act(() => useAuth.getState().cancelMfa());
    await flushUntil(() => mounted!.container.querySelector("[role=alert]") !== null);
    clickButton(mounted.container, "OK");
    await flushUntil(() => mounted!.container.textContent?.includes("Reset password with recovery key"));
  });
});
