/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";
import { buttonWithText, passwordField, submitPasswordForm } from "./passwordFormTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    getPermission: vi.fn(),
    vaultStatus: vi.fn(),
    initMaster: vi.fn(),
    initDpapi: vi.fn(),
    unlock: vi.fn(),
    changePassword: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    aiApi: {
      getPermission: mocks.getPermission,
      setPermission: vi.fn(),
    },
    vaultApi: {
      status: mocks.vaultStatus,
      initDpapi: mocks.initDpapi,
      initMaster: mocks.initMaster,
      unlock: mocks.unlock,
      changePassword: mocks.changePassword,
      setAutoLock: vi.fn(),
    },
    assetApi: {
      auditQuery: vi.fn().mockResolvedValue([]),
    },
  };
});
vi.mock("../../ui/dialogs", () => ({ ask: vi.fn(), promptText: vi.fn() }));
vi.mock("../../features/settings/MemoryCard", () => ({ MemoryCard: () => null }));
vi.mock("../../features/settings/KnownHostsCard", () => ({ KnownHostsCard: () => null }));
vi.mock("../../features/settings/SyncCard", () => ({ SyncCard: () => null }));
vi.mock("../../features/ai/ModelPanel", () => ({ ModelManager: () => null }));

import { SettingsView } from "../../features/settings/SettingsView";
import { useUi } from "../../app/store";

const NOT_INIT_VAULT = {
  initialized: false,
  mode: "not_init" as const,
  unlocked: false,
  autoLockMinutes: 30,
  passwordless: false,
};
const MASTER_VAULT = {
  initialized: true,
  mode: "master" as const,
  unlocked: true,
  autoLockMinutes: 30,
  passwordless: false,
  systemProtection: false,
};
const DPAPI_VAULT = { initialized: true, mode: "dpapi" as const, unlocked: true, autoLockMinutes: 30, passwordless: false };
const PASSWORDLESS_VAULT = {
  initialized: true,
  mode: "master" as const,
  unlocked: true,
  autoLockMinutes: 30,
  passwordless: true,
  systemProtection: false,
};

let mounted: MountedView | undefined;

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

function vaultCard(): HTMLElement | null {
  for (const section of mounted?.container.querySelectorAll("section") ?? []) {
    if (section.textContent?.includes("Credential protection")) return section;
  }
  return null;
}

function protectionToggle(): HTMLInputElement | null {
  return vaultCard()?.querySelector<HTMLInputElement>('input[type="checkbox"]') ?? null;
}

function passwordInput(): HTMLInputElement | null {
  return vaultCard()?.querySelector<HTMLInputElement>('input[type="password"]') ?? null;
}

async function waitForVaultText(fragment: string) {
  await flushUntil(() => (vaultCard()?.textContent ?? "").includes(fragment));
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast });
  mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
  mocks.vaultStatus.mockResolvedValue(NOT_INIT_VAULT);
  mocks.initMaster.mockResolvedValue(undefined);
  mocks.unlock.mockResolvedValue(undefined);
  mocks.changePassword.mockResolvedValue(undefined);
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("SettingsView first-run credential protection guidance", () => {
  it("explains that credentials cannot be saved before protection is initialized", async () => {
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Not initialized");

    const text = vaultCard()?.textContent ?? "";
    expect(text).toContain("Not initialized yet: you can save passwords or private keys only after enabling protection.");
    expect(text).not.toContain("no password is needed");
    expect(text).not.toContain("without a password");
  });

  it("initializes protection and refreshes state after the toggle is enabled and a password is set", async () => {
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Not initialized");

    mocks.vaultStatus.mockResolvedValue(MASTER_VAULT);
    click(protectionToggle()!);
    await flushUntil(() => passwordInput() !== null);
    expect(vaultCard()?.textContent).toContain("If you forget it, saved credentials cannot be recovered.");

    setInputValue(passwordInput()!, "first-run-password");
    const enableButton = Array.from(vaultCard()!.querySelectorAll("button")).find(
      (b) => b.textContent === "Enable protection",
    );
    expect(enableButton).toBeDefined();
    click(enableButton!);
    await flushUntil(() =>
      mocks.initMaster.mock.calls.length > 0 && mocks.toast.mock.calls.length > 0 &&
      (vaultCard()?.textContent ?? "").includes("On") && passwordInput() === null,
    );

    expect(mocks.initMaster).toHaveBeenCalledWith("first-run-password");
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("Password protection turned on"));
    expect(mocks.vaultStatus.mock.calls.length).toBeGreaterThanOrEqual(2);
    expect(passwordInput()).toBeNull();
  });

  it("shows enabled state and startup password requirement in master-password mode", async () => {
    mocks.vaultStatus.mockResolvedValue(MASTER_VAULT);
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("On");

    const text = vaultCard()?.textContent ?? "";
    expect(text).toContain("the password is required at every launch before credentials can be used");
    expect(protectionToggle()!.checked).toBe(true);
  });

  it("shows disabled state and system key protection guidance in system passwordless mode", async () => {
    mocks.vaultStatus.mockResolvedValue(DPAPI_VAULT);
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Not enabled");

    const text = vaultCard()?.textContent ?? "";
    expect(text).toContain("credentials are protected by a system-level key and used directly after launch");
    expect(text).not.toContain("Not initialized");
  });

  it("allows initialization with a blank password", async () => {
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Not initialized");

    mocks.vaultStatus.mockResolvedValue(MASTER_VAULT);
    click(protectionToggle()!);
    await flushUntil(() => passwordInput() !== null);
    expect(vaultCard()?.textContent).toContain("Leave it blank for no password");

    const enableButton = Array.from(vaultCard()!.querySelectorAll("button")).find(
      (b) => b.textContent === "Enable protection",
    );
    expect(enableButton).toBeDefined();
    expect(enableButton!.disabled).toBe(false);
    click(enableButton!);
    await flushUntil(() =>
      mocks.initMaster.mock.calls.length > 0 && mocks.toast.mock.calls.length > 0 &&
      (vaultCard()?.textContent ?? "").includes("On") && passwordInput() === null,
    );

    expect(mocks.initMaster).toHaveBeenCalledWith("");
    expect(mocks.toast).toHaveBeenCalledWith("success", "Initialization complete, no password set");
    expect(mocks.vaultStatus.mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it("shows encryption enabled without a password and the set-password entry in a passwordless vault, without auto-lock", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_VAULT);
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Encryption enabled · no password set");

    const text = vaultCard()?.textContent ?? "";
    expect(text).toContain("credentials are stored encrypted and work without a password, but anyone with the data directory can decrypt them");
    expect(text).not.toContain("Not enabled");
    expect(text).not.toContain("Not initialized");
    expect(text).not.toContain("Auto-lock when idle");
    expect(text).not.toContain("Lock and unlock on the \"Credentials\" page");
    expect(protectionToggle()!.checked).toBe(false);
    const buttons = Array.from(vaultCard()!.querySelectorAll("button")).map((b) => b.textContent);
    expect(buttons).toContain("Set password");
    expect(buttons).not.toContain("Change password");
  });

  it("uses the change-password flow with an empty old password when setting a password in a passwordless vault", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_VAULT);
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Encryption enabled · no password set");

    click(buttonWithText(vaultCard()!, "Set password")!);
    await flushUntil(() => passwordField(vaultCard()!, "New password") !== null);
    await submitPasswordForm(vaultCard()!, { next: "brand-new-password" }, "Set password");
    await flushUntil(() => mocks.changePassword.mock.calls.length > 0);

    expect(mocks.unlock).toHaveBeenCalledWith("");
    expect(mocks.changePassword).toHaveBeenCalledWith("", "brand-new-password");
    expect(mocks.initMaster).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Password protection turned on · credentials are not affected");
    await flushUntil(() => mocks.vaultStatus.mock.calls.length >= 2);
  });
  it("enters the set-password flow instead of reinitializing when the passwordless vault toggle is changed", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_VAULT);
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Encryption enabled · no password set");

    click(protectionToggle()!);
    await flushUntil(() => passwordField(vaultCard()!, "New password") !== null);
    await submitPasswordForm(vaultCard()!, { next: "brand-new-password" }, "Set password");
    await flushUntil(() => mocks.changePassword.mock.calls.length > 0);

    expect(mocks.initMaster).not.toHaveBeenCalled();
    expect(mocks.changePassword).toHaveBeenCalledWith("", "brand-new-password");
    await flushUntil(() => passwordInput() === null);
  });
  it("cannot set an empty or mismatched password and cancels without changes", async () => {
    mocks.vaultStatus.mockResolvedValue(PASSWORDLESS_VAULT);
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("Encryption enabled · no password set");

    click(buttonWithText(vaultCard()!, "Set password")!);
    await flushUntil(() => passwordField(vaultCard()!, "New password") !== null);
    expect(buttonWithText(vaultCard()!, "Set password")?.disabled).toBe(true);
    setInputValue(passwordField(vaultCard()!, "New password")!, "brand-new-password");
    setInputValue(passwordField(vaultCard()!, "Confirm new password")!, "brand-new-passw0rd");
    await flush();
    expect(vaultCard()?.textContent).toContain("The two entries do not match");
    expect(buttonWithText(vaultCard()!, "Set password")?.disabled).toBe(true);
    click(buttonWithText(vaultCard()!, "Cancel")!);
    await flush();

    expect(passwordField(vaultCard()!, "New password")).toBeNull();
    expect(mocks.changePassword).not.toHaveBeenCalled();
    expect(mocks.initMaster).not.toHaveBeenCalled();
  });
  it("uses an empty password to disable protection when the toggle is switched off", async () => {
    mocks.vaultStatus.mockResolvedValue(MASTER_VAULT);
    const { ask, promptText } = await import("../../ui/dialogs");
    vi.mocked(ask).mockResolvedValue(true);
    vi.mocked(promptText).mockResolvedValue("current-password");
    mounted = withClient(createElement(SettingsView));
    await waitForVaultText("On");

    protectionToggle()!.click();
    await flushUntil(() => mocks.changePassword.mock.calls.length > 0);

    expect(ask).not.toHaveBeenCalled();
    expect(promptText).toHaveBeenCalledWith(expect.stringContaining("anyone who obtains the data directory can decrypt them"), "", { secret: true });
    expect(mocks.changePassword).toHaveBeenCalledWith("current-password", "");
    expect(mocks.initDpapi).not.toHaveBeenCalled();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Password protection turned off");
  });
});
